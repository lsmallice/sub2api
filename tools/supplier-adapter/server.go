package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	upstreamLimit    = 2 << 20
	submissionLimit  = 16 << 10
	upstreamTimeout  = 30 * time.Second
	idempotencyKeyRe = `^[A-Za-z0-9._:-]{8,100}$`
	adapterUserAgent = "sub2api-supplier-adapter/1"
)

var idempotencyRe = regexp.MustCompile(idempotencyKeyRe)

type handler struct {
	cfg    *config
	client *http.Client
	now    func() time.Time
}

func newHandler(cfg *config) http.Handler {
	h := &handler{
		cfg: cfg,
		client: &http.Client{
			Timeout: upstreamTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: time.Now,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.health)
	mux.HandleFunc("GET /{vendor}/catalog", h.catalog)
	mux.HandleFunc("POST /{vendor}/refills", h.submit)
	mux.HandleFunc("GET /{vendor}/refills/{id}/delivery", h.delivery)
	mux.HandleFunc("GET /{vendor}/refills/{id}", h.status)
	return mux
}

func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	vendors := map[string]string{}
	for name, v := range h.cfg.Vendors {
		if v.Key != "" {
			vendors[name] = "fixed"
		} else {
			vendors[name] = "passthrough"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vendors": vendors})
}

// resolve maps the path prefix to a vendor and decides which bearer token is
// sent upstream.
//
// The main site stores the vendor's own API key in the supplier connection, so
// the default mode forwards the bearer token it presents. A key configured on
// the adapter (VENDOR_<NAME>_KEY) takes precedence and lets the site carry an
// unrelated token instead. Either way the token never reaches a log.
func (h *handler) resolve(w http.ResponseWriter, r *http.Request) (*vendorConfig, string, bool) {
	name := r.PathValue("vendor")
	cfg, ok := h.cfg.Vendors[name]
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_vendor")
		return nil, "", false
	}
	presented := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if h.cfg.Token != "" {
		if len(presented) != len(h.cfg.Token) || subtle.ConstantTimeCompare([]byte(presented), []byte(h.cfg.Token)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return nil, "", false
		}
	}
	key := cfg.Key
	if key == "" {
		key = strings.TrimSpace(presented)
	}
	if key == "" {
		writeError(w, http.StatusServiceUnavailable, "vendor_not_configured")
		return nil, "", false
	}
	return cfg, key, true
}

func (h *handler) catalog(w http.ResponseWriter, r *http.Request) {
	v, key, ok := h.resolve(w, r)
	if !ok {
		return
	}
	status, _, body, err := h.call(r, v, key, http.MethodGet, v.Base+"/catalog", nil, "")
	if err != nil {
		log.Printf("%s catalog transport error", v.Name)
		writeError(w, http.StatusBadGateway, "upstream_unreachable")
		return
	}
	if status < 200 || status >= 300 {
		writeUpstreamError(w, status)
		return
	}
	out, err := normalizeCatalog(body, h.reserved(r, v, key))
	if err != nil {
		log.Printf("%s catalog rejected: %v", v.Name, err)
		writeError(w, http.StatusBadGateway, "invalid_catalog")
		return
	}
	writeRaw(w, http.StatusOK, out)
}

// reserved reports the vendor's held amount. supplier-v1 requires the field;
// when the vendor has no account endpoint the adapter reports zero, which the
// main site treats as display-only information.
func (h *handler) reserved(r *http.Request, v *vendorConfig, key string) string {
	if v.HeldPath == "" {
		return "0"
	}
	// HeldPath is documented against the origin, not the developer API root:
	// the account endpoint lives at /api/customer/refund-studio/v1/me while
	// the catalog root already ends in /api/customer/developer/v1.
	parsed, err := url.Parse(v.Base)
	if err != nil || parsed.Host == "" {
		return "0"
	}
	status, _, body, err := h.call(r, v, key, http.MethodGet, parsed.Scheme+"://"+parsed.Host+v.HeldPath, nil, "")
	if err != nil || status < 200 || status >= 300 {
		log.Printf("%s reserved unavailable, reporting 0", v.Name)
		return "0"
	}
	var doc struct {
		Held json.RawMessage `json:"held"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return "0"
	}
	units, err := money(doc.Held)
	if err != nil {
		return "0"
	}
	// The vendor expresses the account balance in units where 100 units are
	// one point; supplier-v1 amounts are points.
	value, ok := new(big.Rat).SetString(units)
	if !ok {
		return "0"
	}
	value.Quo(value, big.NewRat(100, 1))
	text := value.FloatString(8)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	if text == "" || text == "-0" {
		return "0"
	}
	return text
}

func (h *handler) submit(w http.ResponseWriter, r *http.Request) {
	v, key, ok := h.resolve(w, r)
	if !ok {
		return
	}
	idem := r.Header.Get("Idempotency-Key")
	if !idempotencyRe.MatchString(idem) {
		writeError(w, http.StatusBadRequest, "invalid_idempotency_key")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, submissionLimit+1))
	if err != nil || len(body) > submissionLimit || !json.Valid(body) {
		writeError(w, http.StatusBadRequest, "invalid_submission")
		return
	}
	// The delivery document shape is fixed for the whole order, so the format
	// is forced here and the main site cannot accidentally receive CPA JSON.
	var submission map[string]json.RawMessage
	if json.Unmarshal(body, &submission) != nil {
		writeError(w, http.StatusBadRequest, "invalid_submission")
		return
	}
	submission["format"] = json.RawMessage(`"sub2api"`)
	forward, _ := json.Marshal(submission)

	status, _, raw, err := h.call(r, v, key, http.MethodPost, v.Base+"/refills", forward, idem)
	if err != nil {
		log.Printf("%s submit transport error", v.Name)
		writeError(w, http.StatusBadGateway, "upstream_unreachable")
		return
	}
	if status < 200 || status >= 300 {
		writeUpstreamError(w, status)
		return
	}
	job, err := normalizeJob(raw)
	if err != nil {
		log.Printf("%s submit rejected: %v", v.Name, err)
		writeError(w, http.StatusBadGateway, "invalid_job")
		return
	}
	h.completeJob(r, v, key, job)
	writeJSON(w, http.StatusOK, job)
}

func (h *handler) status(w http.ResponseWriter, r *http.Request) {
	v, key, ok := h.resolve(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !identifierRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid_order_id")
		return
	}
	job, status, err := h.fetchJob(r, v, key, id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_unreachable")
		return
	}
	if status < 200 || status >= 300 {
		writeUpstreamError(w, status)
		return
	}
	h.completeJob(r, v, key, job)
	writeJSON(w, http.StatusOK, job)
}

func (h *handler) delivery(w http.ResponseWriter, r *http.Request) {
	v, key, ok := h.resolve(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !identifierRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid_order_id")
		return
	}
	// The delivery document must carry the version the status document
	// reported, so status is authoritative and is read first.
	job, status, err := h.fetchJob(r, v, key, id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_unreachable")
		return
	}
	if status < 200 || status >= 300 {
		writeUpstreamError(w, status)
		return
	}
	if !job.ResultReady {
		writeError(w, http.StatusConflict, "delivery_not_ready")
		return
	}
	status, _, raw, err := h.call(r, v, key, http.MethodGet, v.Base+"/refills/"+id+"/delivery", nil, "")
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_unreachable")
		return
	}
	if status < 200 || status >= 300 {
		writeUpstreamError(w, status)
		return
	}
	out, _, err := normalizeDelivery(raw, id, job.DeliveryVersion, h.now())
	if err != nil {
		log.Printf("%s delivery rejected: %v", v.Name, err)
		writeError(w, http.StatusBadGateway, "invalid_delivery")
		return
	}
	writeRaw(w, http.StatusOK, out)
}

// completeJob fills the identity the main site needs before it will treat a
// job as ready. A vendor task object carries no email, so it is read from the
// delivery document. If that read fails the job is reported as not ready
// instead of fabricating an identity; the worker simply polls again.
func (h *handler) completeJob(r *http.Request, v *vendorConfig, key string, job *supplierJob) {
	if !job.ResultReady || job.Email != "" {
		return
	}
	status, _, raw, err := h.call(r, v, key, http.MethodGet, v.Base+"/refills/"+job.ID+"/delivery", nil, "")
	if err != nil || status < 200 || status >= 300 {
		log.Printf("%s delivery identity unavailable for %s", v.Name, job.ID)
		job.ResultReady = false
		job.DeliveryVersion = 0
		return
	}
	_, identity, err := normalizeDelivery(raw, job.ID, job.DeliveryVersion, h.now())
	if err != nil || identity == "" {
		job.ResultReady = false
		job.DeliveryVersion = 0
		return
	}
	job.Email = identity
}

func (h *handler) fetchJob(r *http.Request, v *vendorConfig, key, id string) (*supplierJob, int, error) {
	status, _, raw, err := h.call(r, v, key, http.MethodGet, v.Base+"/refills/"+id, nil, "")
	if err != nil {
		return nil, 0, err
	}
	if status < 200 || status >= 300 {
		return nil, status, nil
	}
	job, err := normalizeJob(raw)
	if err != nil {
		return nil, 0, errInvalid
	}
	return job, status, nil
}

func (h *handler) call(r *http.Request, v *vendorConfig, key, method, target string, body []byte, idempotency string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(r.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", adapterUserAgent)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", idempotency)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, upstreamLimit+1))
	if readErr != nil || len(data) > upstreamLimit {
		return 0, nil, nil, errors.New("upstream body too large")
	}
	return resp.StatusCode, resp.Header, data, nil
}

func writeUpstreamError(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusGone, http.StatusTooManyRequests:
		writeError(w, status, "upstream_error")
	default:
		writeError(w, http.StatusBadGateway, "upstream_error")
	}
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": code}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		http.Error(w, `{"error":{"code":"internal"}}`, http.StatusInternalServerError)
		return
	}
	writeRaw(w, status, data)
}

func writeRaw(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
