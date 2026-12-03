package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type happyFirstTokenGroupReader struct {
	groups map[int64]*Group
}

func (r *happyFirstTokenGroupReader) GetByID(_ context.Context, id int64) (*Group, error) {
	if r != nil {
		if group, ok := r.groups[id]; ok {
			return group, nil
		}
	}
	return nil, errors.New("group not found")
}

func TestDefaultHappyFirstTokenSettings(t *testing.T) {
	v := DefaultHappyFirstTokenSettings()
	require.False(t, v.Enabled)
	require.False(t, v.DeltaMode)
	require.Equal(t, 100, v.MinDelayMS)
	require.Equal(t, 1000, v.MaxDelayMS)
	require.Empty(t, v.GroupOverrides)
	require.NoError(t, v.Validate())
}

func TestHappyFirstTokenSettingsValidate(t *testing.T) {
	delta := true
	cases := []struct {
		name    string
		value   HappyFirstTokenSettings
		wantErr bool
	}{
		{name: "zero range", value: HappyFirstTokenSettings{}},
		{name: "negative min", value: HappyFirstTokenSettings{MinDelayMS: -1, MaxDelayMS: 10}, wantErr: true},
		{name: "max above limit", value: HappyFirstTokenSettings{MaxDelayMS: 60001}, wantErr: true},
		{name: "min after max", value: HappyFirstTokenSettings{MinDelayMS: 20, MaxDelayMS: 10}, wantErr: true},
		{name: "duplicate group", value: HappyFirstTokenSettings{GroupOverrides: []HappyFirstTokenGroupOverride{
			{GroupID: 1}, {GroupID: 1},
		}}, wantErr: true},
		{name: "non-positive group", value: HappyFirstTokenSettings{GroupOverrides: []HappyFirstTokenGroupOverride{
			{GroupID: 0},
		}}, wantErr: true},
		{name: "override bad range", value: HappyFirstTokenSettings{GroupOverrides: []HappyFirstTokenGroupOverride{
			{GroupID: 1, MinDelayMS: 50, MaxDelayMS: 40},
		}}, wantErr: true},
		{name: "valid override", value: HappyFirstTokenSettings{GroupOverrides: []HappyFirstTokenGroupOverride{
			{GroupID: 1, Enabled: true, DeltaMode: &delta, MinDelayMS: 10, MaxDelayMS: 20},
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.value.Validate()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestHappyFirstTokenSettingsForGroup(t *testing.T) {
	off := false
	global := HappyFirstTokenSettings{
		Enabled: true, DeltaMode: true, MinDelayMS: 100, MaxDelayMS: 200,
		GroupOverrides: []HappyFirstTokenGroupOverride{
			{GroupID: 7, Enabled: false, DeltaMode: &off, MinDelayMS: 0, MaxDelayMS: 0},
			{GroupID: 8, Enabled: true, MinDelayMS: 10, MaxDelayMS: 20},
		},
	}

	require.Equal(t, HappyFirstTokenSettings{Enabled: true, DeltaMode: true, MinDelayMS: 100, MaxDelayMS: 200},
		global.ForGroup(1), "a group without an override inherits the global values")

	overridden := global.ForGroup(7)
	require.False(t, overridden.Enabled)
	require.False(t, overridden.DeltaMode)
	require.Zero(t, overridden.MinDelayMS)
	require.Zero(t, overridden.MaxDelayMS)

	require.True(t, global.ForGroup(8).DeltaMode,
		"an override without delta_mode inherits the global delta mode")
	require.Equal(t, 20, global.ForGroup(8).MaxDelayMS)
}

func TestHappyFirstTokenSettingsRoundTrip(t *testing.T) {
	repo := &gatewayTTLSettingRepo{data: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	want := HappyFirstTokenSettings{Enabled: true, DeltaMode: true, MinDelayMS: 100, MaxDelayMS: 300}

	require.NoError(t, svc.UpdateHappyFirstTokenSettings(context.Background(), want))
	got, err := svc.GetHappyFirstTokenSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, want, svc.happyFirstTokenSettings(context.Background()),
		"the request-path cache must observe the saved value immediately")
}

func TestHappyFirstTokenSettingsMissingOrMalformed(t *testing.T) {
	ctx := context.Background()
	svc := NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{}}, &config.Config{})
	got, err := svc.GetHappyFirstTokenSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, DefaultHappyFirstTokenSettings(), got)

	svc = NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{SettingKeyHappyFirstToken: "{"}}, &config.Config{})
	got, err = svc.GetHappyFirstTokenSettings(ctx)
	require.Error(t, err)
	require.Equal(t, DefaultHappyFirstTokenSettings(), got)
	require.Equal(t, DefaultHappyFirstTokenSettings(), svc.happyFirstTokenSettings(ctx))
}

func TestUpdateHappyFirstTokenSettingsValidatesGroups(t *testing.T) {
	ctx := context.Background()
	svc := NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{}}, &config.Config{})
	withOverride := HappyFirstTokenSettings{
		MinDelayMS:     0,
		MaxDelayMS:     100,
		GroupOverrides: []HappyFirstTokenGroupOverride{{GroupID: 7, Enabled: true, MinDelayMS: 10, MaxDelayMS: 20}},
	}

	require.Error(t, svc.UpdateHappyFirstTokenSettings(ctx, withOverride),
		"a group override cannot be saved without a group reader")

	svc.defaultSubGroupReader = &happyFirstTokenGroupReader{groups: map[int64]*Group{
		7: {ID: 7, Platform: PlatformAnthropic},
	}}
	require.Error(t, svc.UpdateHappyFirstTokenSettings(ctx, withOverride),
		"only OpenAI groups may carry an override")

	svc.defaultSubGroupReader = &happyFirstTokenGroupReader{groups: map[int64]*Group{
		7: {ID: 7, Platform: PlatformOpenAI},
	}}
	require.NoError(t, svc.UpdateHappyFirstTokenSettings(ctx, withOverride))

	svc.defaultSubGroupReader = nil
	require.NoError(t, svc.UpdateHappyFirstTokenSettings(ctx, HappyFirstTokenSettings{MinDelayMS: 0, MaxDelayMS: 100}),
		"a global-only configuration needs no group validation")
}
