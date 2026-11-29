package core

import (
	"errors"
	"testing"
	"time"
)

func TestResourcePolicyValidate(t *testing.T) {
	tests := []struct {
		name    string
		policy  ResourcePolicy
		wantErr bool
	}{
		{
			name:    "valid",
			policy:  ResourcePolicy{Limit: 10, Window: time.Minute},
			wantErr: false,
		},
		{
			name:    "zero limit",
			policy:  ResourcePolicy{Limit: 0, Window: time.Minute},
			wantErr: true,
		},
		{
			name:    "negative limit",
			policy:  ResourcePolicy{Limit: -5, Window: time.Minute},
			wantErr: true,
		},
		{
			name:    "zero window",
			policy:  ResourcePolicy{Limit: 10, Window: 0},
			wantErr: true,
		},
		{
			name:    "negative window",
			policy:  ResourcePolicy{Limit: 10, Window: -time.Second},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.policy.Validate()
			if tc.wantErr {
				if !errors.Is(err, ErrConfigInvalid) {
					t.Fatalf("expected ErrConfigInvalid, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestResourceConfigValidate(t *testing.T) {
	validDefault := ResourcePolicy{Limit: 100, Window: time.Minute}

	tests := []struct {
		name    string
		cfg     ResourceConfig
		wantErr bool
	}{
		{
			name: "valid with overrides",
			cfg: ResourceConfig{
				Strategy:      SlidingWindow,
				DefaultPolicy: validDefault,
				Resources: map[string]ResourcePolicy{
					"login":  {Limit: 5, Window: time.Minute},
					"search": {Limit: 50, Window: time.Second},
				},
			},
			wantErr: false,
		},
		{
			name: "invalid default policy",
			cfg: ResourceConfig{
				Strategy:      SlidingWindow,
				DefaultPolicy: ResourcePolicy{Limit: 0, Window: time.Minute},
			},
			wantErr: true,
		},
		{
			name: "empty resource name",
			cfg: ResourceConfig{
				Strategy:      SlidingWindow,
				DefaultPolicy: validDefault,
				Resources: map[string]ResourcePolicy{
					"": {Limit: 5, Window: time.Minute},
				},
			},
			wantErr: true,
		},
		{
			name: "invalid resource policy",
			cfg: ResourceConfig{
				Strategy:      SlidingWindow,
				DefaultPolicy: validDefault,
				Resources: map[string]ResourcePolicy{
					"login": {Limit: 5, Window: 0},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr {
				if !errors.Is(err, ErrConfigInvalid) {
					t.Fatalf("expected ErrConfigInvalid, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
