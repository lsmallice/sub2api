package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// UpstreamWalletChannelKey is an explicit attribution for reports only.
// Sub2API often omits the UID and New API can hide the token value.
const UpstreamWalletChannelKey = "upstream_wallet_channel_id"

func normalizeUpstreamWalletChannel(extra map[string]any) error {
	if extra[UpstreamWalletChannelKey] == nil {
		delete(extra, UpstreamWalletChannelKey)
		return nil
	}
	var id int64
	raw, err := json.Marshal(extra[UpstreamWalletChannelKey])
	if err != nil || json.Unmarshal(raw, &id) != nil || id <= 0 || id > 1<<53-1 {
		return infraerrors.BadRequest("INVALID_UPSTREAM_WALLET_CHANNEL", "Invalid wallet channel ID")
	}
	return nil
}

func upstreamAssetOwner(channel *UpstreamChannel, userID int64) string {
	if userID > 0 {
		return fmt.Sprintf("uid:%d", userID)
	}
	if channel.AuthUserID != nil && *channel.AuthUserID > 0 {
		return fmt.Sprintf("uid:%d", *channel.AuthUserID)
	}
	if channel.ID > 0 && strings.TrimSpace(channel.Username) != "" {
		return fmt.Sprintf("channel:%d:%s", channel.ID, channel.Username)
	}
	return ""
}

func declaredNewAPIWallet(a *Account, binding NewAPIRateBinding, quote NewAPIRateSnapshot) bool {
	return binding.Source == "channel" && binding.ChannelID > 0 && binding.TokenID > 0 &&
		quote.Source == newAPIBoundRate && int64(a.getExtraInt(UpstreamWalletChannelKey)) == binding.ChannelID
}

// Only the aggregate read model uses this fingerprint. Retain the tenant,
// upstream path, routing headers and actual proxy even when a UID is known.
func upstreamAssetWallet(a *Account, target upstreamBillingProbeTarget, base string, snapshot *UpstreamBillingProbeSnapshot, owner string) string {
	site := canonicalAccountOpsSite(base)
	if owner == "" || site == "" || snapshot.Balance == nil || snapshot.Balance.Data["wallet_route_identity"] != upstreamWalletRouteProof(a, target, base) {
		return ""
	}
	if snapshot.UpstreamKind == UpstreamKindNewAPI {
		// New API probes are site-root scoped. The managed catalog also accepts
		// the www alias, but only after the key has matched a specific owner.
		site = newAPIRateSite(base)
	}
	route := upstreamNewAPIPublicWalletRoute(a, target, site)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%x\x00%s", upstreamProbeSubsiteScope(a), snapshot.UpstreamKind, site, route, owner))))
}

func (s *UpstreamBillingProbeService) identifyUpstreamAsset(ctx context.Context, a *Account, target upstreamBillingProbeTarget, base string, previous, snapshot *UpstreamBillingProbeSnapshot) {
	b := snapshot.Balance
	if b == nil || b.Status != UpstreamBalanceStatusOK || b.Data["wallet_route_identity"] != upstreamWalletRouteProof(a, target, base) {
		return
	}
	b.AssetKey = upstreamExactKeyBalanceCacheKey(a, target, base)
	if snapshot.UpstreamKind == UpstreamKindNewAPI && b.AssetWallet != "" {
		return
	}
	_, _, uid := accountOpsUpstreamIdentity(a)
	if uid > 0 {
		b.AssetWallet = upstreamAssetWallet(a, target, base, snapshot, fmt.Sprintf("uid:%d", uid))
		return
	}
	if a.SubsiteID != nil {
		return
	}
	if snapshot.UpstreamKind == UpstreamKindNewAPI {
		// A balance-only wake or an unavailable catalog must not turn a known
		// wallet into two assets. A successful lookup of a new owner wins above.
		if previous != nil && previous.Balance != nil && previous.Balance.AssetKey == b.AssetKey && b.AssetKey != "" &&
			previous.UpstreamKind == snapshot.UpstreamKind && snapshot.NewAPIRate != nil &&
			(snapshot.NewAPIRate.Error == "channel_unavailable" || (snapshot.NewAPIRate.Error == "" &&
				(snapshot.NewAPIRate.Source == newAPIChannelRate || snapshot.NewAPIRate.Source == newAPIBoundRate))) {
			b.AssetWallet = previous.Balance.AssetWallet
		}
		return
	}
	if snapshot.UpstreamKind != UpstreamKindSub2API {
		return
	}
	b.AssetWallet = ""
	id := int64(a.getExtraInt(UpstreamWalletChannelKey))
	channels := s.rateChannels.Load()
	if id <= 0 || channels == nil || channels.repo == nil {
		return
	}
	// Metadata only. This association never initiates a login or a key lookup.
	c, err := channels.repo.GetUpstreamChannel(ctx, id)
	if err != nil || c == nil || c.ID != id || c.SiteKind != UpstreamChannelSiteKindSub2API || c.Status != UpstreamChannelStatusActive ||
		canonicalAccountOpsSite(c.SiteURL) != canonicalAccountOpsSite(base) {
		return
	}
	b.AssetWallet = upstreamAssetWallet(a, target, base, snapshot, upstreamAssetOwner(c, 0))
}
