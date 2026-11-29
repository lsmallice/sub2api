package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

// The app receives a restricted Unix socket, never the Docker socket or a shell.
type deploymentClient struct {
	client  *http.Client
	enabled bool
}

func newDeploymentClient() *deploymentClient {
	socket := os.Getenv("DEPLOYMENT_CONTROL_SOCKET")
	return &deploymentClient{enabled: socket != "", client: &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
		}},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type deploymentAction struct {
	Action         string `json:"action"`
	Revision       int64  `json:"revision"`
	RequestID      string `json:"request_id"`
	Tag            string `json:"tag,omitempty"`
	Slot           string `json:"slot,omitempty"`
	Percent        int    `json:"percent"`
	ObserveSeconds int    `json:"observe_seconds,omitempty"`
	ActorID        int64  `json:"actor_id"`
}

var deploymentID = regexp.MustCompile(`^[a-zA-Z0-9-]{16,80}$`)
var deploymentTag = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

func (h *SystemHandler) DeploymentStatus(c *gin.Context) {
	h.deploymentRequest(c, http.MethodGet, "/status", nil)
}

func (h *SystemHandler) DeploymentReleases(c *gin.Context) {
	h.deploymentRequest(c, http.MethodGet, "/releases", nil)
}

func (h *SystemHandler) DeploymentAction(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Error(c, http.StatusUnauthorized, "Authentication required")
		return
	}
	var req deploymentAction
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || !deploymentID.MatchString(req.RequestID) || req.Revision < 0 {
		response.Error(c, http.StatusBadRequest, "Invalid deployment request")
		return
	}
	switch req.Action {
	case "prepare":
		if !deploymentTag.MatchString(req.Tag) {
			response.Error(c, 400, "Invalid release tag")
			return
		}
	case "traffic", "rollout":
		if (req.Slot != "blue" && req.Slot != "green") || req.Percent < 0 || req.Percent > 100 ||
			(req.Action == "rollout" && (req.ObserveSeconds < 30 || req.ObserveSeconds > 1800)) {
			response.Error(c, 400, "Invalid rollout settings")
			return
		}
	case "pause", "resume", "rollback", "finalize":
	default:
		response.Error(c, 400, "Unknown deployment action")
		return
	}
	req.ActorID = subject.UserID
	body, _ := json.Marshal(req)
	h.deploymentRequest(c, http.MethodPost, "/actions", body)
}

func (h *SystemHandler) deploymentRequest(c *gin.Context, method, path string, body []byte) {
	if h.deploy == nil || !h.deploy.enabled {
		if method == http.MethodGet && path == "/status" {
			response.Success(c, gin.H{"configured": false})
		} else {
			response.Error(c, http.StatusServiceUnavailable, "Deployment controller is not configured")
		}
		return
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), method, "http://deployment"+path, bytes.NewReader(body))
	if err != nil {
		response.Error(c, 500, "Invalid deployment request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := h.deploy.client.Do(req)
	if err != nil {
		response.Error(c, 503, "Deployment controller is unavailable; no operation was retried")
		return
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 || !json.Valid(data) {
		response.Error(c, 502, "Invalid deployment controller response")
		return
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &failure)
		if failure.Message == "" {
			failure.Message = "Deployment operation failed"
		}
		status := res.StatusCode
		if status != 400 && status != 409 && status != 503 {
			status = 502
		}
		response.Error(c, status, failure.Message)
		return
	}
	response.Success(c, json.RawMessage(data))
}
