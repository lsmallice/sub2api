package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const SettingKeyHappyFirstToken = "happy_first_token_settings"

// HappyFirstTokenGroupOverride overrides the global prelude for one API-key
// group. GroupID must be a positive OpenAI group.
type HappyFirstTokenGroupOverride struct {
	GroupID    int64 `json:"group_id"`
	Enabled    bool  `json:"enabled"`
	DeltaMode  *bool `json:"delta_mode,omitempty"`
	MinDelayMS int   `json:"min_delay_ms"`
	MaxDelayMS int   `json:"max_delay_ms"`
}

// HappyFirstTokenSettings controls an SSE prelude that reports the upstream
// connection to the downstream. The prelude never carries model output, account
// quota or billing data; it only moves the downstream's perceived first token.
type HappyFirstTokenSettings struct {
	GroupOverrides []HappyFirstTokenGroupOverride `json:"group_overrides,omitempty"`
	Enabled        bool                           `json:"enabled"`
	DeltaMode      bool                           `json:"delta_mode"`
	MinDelayMS     int                            `json:"min_delay_ms"`
	MaxDelayMS     int                            `json:"max_delay_ms"`
}

type cachedHappyFirstTokenSettings struct {
	settings  HappyFirstTokenSettings
	expiresAt time.Time
}

func DefaultHappyFirstTokenSettings() HappyFirstTokenSettings {
	return HappyFirstTokenSettings{MinDelayMS: 100, MaxDelayMS: 1000}
}

func (v HappyFirstTokenSettings) Validate() error {
	if v.MinDelayMS < 0 || v.MaxDelayMS > 60000 || v.MinDelayMS > v.MaxDelayMS {
		return fmt.Errorf("delay range must satisfy 0 <= min_delay_ms <= max_delay_ms <= 60000")
	}
	if len(v.GroupOverrides) > 1000 {
		return errors.New("too many group overrides")
	}
	seen := map[int64]bool{}
	for _, g := range v.GroupOverrides {
		if g.GroupID <= 0 || seen[g.GroupID] {
			return errors.New("group overrides require distinct positive group IDs")
		}
		seen[g.GroupID] = true
		if g.MinDelayMS < 0 || g.MaxDelayMS > 60000 || g.MinDelayMS > g.MaxDelayMS {
			return errors.New("invalid group delay range")
		}
	}
	return nil
}

// ForGroup resolves the settings for the request's API-key group. A group
// override replaces the global values completely rather than merging them, so
// an operator can disable one group without inheriting the global delay.
func (v HappyFirstTokenSettings) ForGroup(id int64) HappyFirstTokenSettings {
	for _, g := range v.GroupOverrides {
		if g.GroupID == id {
			deltaMode := v.DeltaMode
			if g.DeltaMode != nil {
				deltaMode = *g.DeltaMode
			}
			return HappyFirstTokenSettings{Enabled: g.Enabled, DeltaMode: deltaMode, MinDelayMS: g.MinDelayMS, MaxDelayMS: g.MaxDelayMS}
		}
	}
	return HappyFirstTokenSettings{Enabled: v.Enabled, DeltaMode: v.DeltaMode, MinDelayMS: v.MinDelayMS, MaxDelayMS: v.MaxDelayMS}
}

func (s *SettingService) GetHappyFirstTokenSettings(ctx context.Context) (HappyFirstTokenSettings, error) {
	v := DefaultHappyFirstTokenSettings()
	if s == nil || s.settingRepo == nil {
		return v, nil
	}
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyHappyFirstToken)
	if errors.Is(err, ErrSettingNotFound) || (err == nil && strings.TrimSpace(raw) == "") {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if err = json.Unmarshal([]byte(raw), &v); err != nil {
		return DefaultHappyFirstTokenSettings(), fmt.Errorf("decode happy first token settings: %w", err)
	}
	if err = v.Validate(); err != nil {
		return DefaultHappyFirstTokenSettings(), err
	}
	return v, nil
}

func (s *SettingService) UpdateHappyFirstTokenSettings(ctx context.Context, v HappyFirstTokenSettings) error {
	if s == nil || s.settingRepo == nil {
		return errors.New("setting repository is unavailable")
	}
	if err := v.Validate(); err != nil {
		return err
	}
	for _, g := range v.GroupOverrides {
		if s.defaultSubGroupReader == nil {
			return errors.New("group validation is unavailable")
		}
		group, err := s.defaultSubGroupReader.GetByID(ctx, g.GroupID)
		if err != nil || group == nil || group.Platform != PlatformOpenAI {
			return errors.New("group override requires a valid OpenAI group")
		}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.happyFirstTokenMu.Lock()
	defer s.happyFirstTokenMu.Unlock()
	if err = s.settingRepo.Set(ctx, SettingKeyHappyFirstToken, string(data)); err != nil {
		return err
	}
	s.happyFirstTokenCache.Store(&cachedHappyFirstTokenSettings{settings: v, expiresAt: time.Now().Add(30 * time.Second)})
	return nil
}

// happyFirstTokenSettings is the request-path reader. It keeps a short cache so
// a hot streaming path does not hit the settings table per request, and falls
// back to the documented defaults when the row is missing or unreadable.
func (s *SettingService) happyFirstTokenSettings(ctx context.Context) HappyFirstTokenSettings {
	if s == nil || s.settingRepo == nil {
		return DefaultHappyFirstTokenSettings()
	}
	if cached, ok := s.happyFirstTokenCache.Load().(*cachedHappyFirstTokenSettings); ok && cached != nil && time.Now().Before(cached.expiresAt) {
		return cached.settings
	}
	s.happyFirstTokenMu.Lock()
	defer s.happyFirstTokenMu.Unlock()
	if cached, ok := s.happyFirstTokenCache.Load().(*cachedHappyFirstTokenSettings); ok && cached != nil && time.Now().Before(cached.expiresAt) {
		return cached.settings
	}
	dbCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	v, err := s.GetHappyFirstTokenSettings(dbCtx)
	ttl := 30 * time.Second
	if err != nil {
		v, ttl = DefaultHappyFirstTokenSettings(), 5*time.Second
	}
	s.happyFirstTokenCache.Store(&cachedHappyFirstTokenSettings{settings: v, expiresAt: time.Now().Add(ttl)})
	return v
}
