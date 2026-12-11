/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package tester

import (
	"testing"
	"time"
	"uuid"

	"github.com/gravwell/gravwell/v4/hosted"
	"github.com/gravwell/gravwell/v4/hosted/configtest"
)

func TestConfig_Verify(t *testing.T) {
	tests := []struct {
		name    string
		config  Config
		wantErr bool
	}{
		{
			name:    "empty config",
			config:  Config{},
			wantErr: false,
		},
		{
			name: "valid interval",
			config: Config{
				Interval: "5s",
			},
			wantErr: false,
		},
		{
			name: "valid UUID and interval",
			config: Config{
				BaseConfig: hosted.BaseConfig{Ingester_UUID: "550e8400-e29b-41d4-a716-446655440000"},
				Interval:   "100ms",
			},
			wantErr: false,
		},
		{
			name: "invalid interval",
			config: Config{
				Interval: "not-a-duration",
			},
			wantErr: true,
		},
		{
			name: "negative interval",
			config: Config{
				Interval: "-5s",
			},
			wantErr: true, // below hosted.MinInterval
		},
		{
			name:    "interval below the minimum",
			config:  Config{Interval: "1ns"},
			wantErr: true,
		},
		{
			name:    "interval at the minimum",
			config:  Config{Interval: "1ms"},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.config.Verify()
			if (err != nil) != tt.wantErr {
				t.Errorf("Config.Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestConfig_Verify_GeneratesUUID(t *testing.T) {
	t.Parallel()
	cfg := Config{}
	if err := cfg.Verify(); err != nil {
		t.Fatalf("Config.Verify() unexpected error: %v", err)
	}
	if cfg.Ingester_UUID != defaultIngesterUUIDStr {
		t.Errorf("Ingester_UUID = %q, want %q", cfg.Ingester_UUID, defaultIngesterUUIDStr)
	}
	if cfg.Ingester_UUID == "" {
		t.Error("Config.Verify() did not generate UUID when empty")
	}
	if _, err := uuid.Parse(cfg.Ingester_UUID); err != nil {
		t.Errorf("Config.Verify() generated invalid UUID: %v", err)
	}
}

func TestConfig_Verify_PreservesExistingUUID(t *testing.T) {
	originalUUID := "550e8400-e29b-41d4-a716-446655440000"
	cfg := Config{
		Ingester_UUID: originalUUID,
	}
	if err := cfg.Verify(); err != nil {
		t.Fatalf("Config.Verify() unexpected error: %v", err)
	}
	if cfg.Ingester_UUID != originalUUID {
		t.Errorf("Config.Verify() changed UUID, got %v want %v", cfg.Ingester_UUID, originalUUID)
	}
}

func TestConfig_interval(t *testing.T) {
	tests := []struct {
		name     string
		interval string
		want     time.Duration
	}{
		{
			name:     "empty interval",
			interval: "",
			want:     defaultInterval,
		},
		{
			name:     "valid interval",
			interval: "5s",
			want:     5 * time.Second,
		},
		{
			name:     "milliseconds",
			interval: "500ms",
			want:     500 * time.Millisecond,
		},
		{
			name:     "minutes",
			interval: "2m",
			want:     2 * time.Minute,
		},
		{
			name:     "invalid interval",
			interval: "invalid",
			want:     defaultInterval,
		},
		{
			name:     "zero interval",
			interval: "0s",
			want:     defaultInterval,
		},
		{
			name:     "negative interval",
			interval: "-5s",
			want:     defaultInterval,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{
				Interval: tt.interval,
			}
			got := cfg.interval()
			if got != tt.want {
				t.Errorf("Config.interval() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_UUID(t *testing.T) {
	tests := []struct {
		name         string
		ingesterUUID string
		want         uuid.UUID
	}{
		{
			name:         "empty UUID",
			ingesterUUID: "",
			want:         uuid.Nil(),
		},
		{
			name:         "valid UUID",
			ingesterUUID: "550e8400-e29b-41d4-a716-446655440000",
			want:         uuid.MustParse("550e8400-e29b-41d4-a716-446655440000"),
		},
		{
			name:         "invalid UUID",
			ingesterUUID: "not-a-uuid",
			want:         uuid.Nil(),
		},
		{
			name:         "malformed UUID",
			ingesterUUID: "550e8400-e29b-41d4",
			want:         uuid.Nil(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{
				Ingester_UUID: tt.ingesterUUID,
			}
			got := cfg.UUID()
			if got != tt.want {
				t.Errorf("Config.UUID() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTesterIngester_Handle(t *testing.T) {
	t.Run("is silent", func(t *testing.T) {
		tester := &TesterIngester{
			Silent: true,
		}
		rt := &hosted.NativeRuntime{} // wacky, but nothing should be called...

		res, err := tester.Handle(t.Context(), rt)
		if err != nil {
			t.Fatalf("TesterIngester.Handle() unexpected error: %v", err)
		}
		if res == nil {
			t.Fatalf("TesterIngester.Handle() returned nil response")
		}
		if res.Delay != defaultInterval {
			t.Fatalf("TesterIngester.Handle() returned wrong delay")
		}
	})
}

func TestConfigEqual(t *testing.T) {
	configtest.CheckEqual(t, Config{
		Ingester_UUID: defaultIngesterUUIDStr,
		Tag_Name:      Tag,
		Interval:      "10s",
		Silent:        true,
		Test_Errors:   true,
	})
}
