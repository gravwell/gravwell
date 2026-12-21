/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package config

import (
	"fmt"
	"net"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseSourceIP(t *testing.T) {
	tsts := []string{
		`192.168.1.1`,
		`10.0.0.1`,
		`172.17.0.2`,
		`1.1.1.1`,
		`dead::beef`,
		`::1`,
	}
	for _, v := range tsts {
		if b, err := ParseSource(v); err != nil {
			t.Fatal(err)
		} else if !b.Equal(net.ParseIP(v)) {
			t.Fatal("bad source result")
		}
	}
}

type ipTest struct {
	v    string
	ipeq string
}

func TestParseSourceIntegter(t *testing.T) {
	tsts := []ipTest{
		ipTest{`1`, `::1`},
		ipTest{`1000`, `::03e8`},
		ipTest{`1000000`, `::000f:4240`},
		ipTest{`0xbeef`, `::beef`},
		ipTest{`0xfeedbeef`, `::feed:beef`},
		ipTest{`feedfebedeadbeef12345678`, `::feed:febe:dead:beef:1234:5678`},
	}
	for _, v := range tsts {
		if b, err := ParseSource(v.v); err != nil {
			t.Fatal(err)
		} else if !b.Equal(net.ParseIP(v.ipeq)) {
			t.Fatal("bad source result", v.v, v.ipeq, b)
		}
	}
}

// gravwell/issues#3534: blank backend targets must not be dialed or count toward the target check.
func TestVerifyDropsBlankTargets(t *testing.T) {
	tests := []struct {
		name    string
		targets string
		want    []string
		wantErr error
	}{
		{
			name: "blank cleartext beside encrypted",
			targets: "Encrypted-Backend-Target=10.0.0.1\n" +
				"Cleartext-Backend-Target= #example of adding a cleartext connection\n",
			want: []string{"tls://10.0.0.1:4024"},
		},
		{
			name: "blank entries of every type mixed with real ones",
			targets: "Cleartext-Backend-Target=\"\"\nCleartext-Backend-Target=10.0.0.1\n" +
				"Encrypted-Backend-Target=\"  \"\nPipe-Backend-Target=\nPipe-Backend-Target=/tmp/pipe\n",
			want: []string{"tcp://10.0.0.1:4023", "pipe:///tmp/pipe"},
		},
		{
			name: "only blank targets",
			targets: "Cleartext-Backend-Target= #comment\nEncrypted-Backend-Target=\n" +
				"Pipe-Backend-Target=\"\"\n",
			wantErr: ErrNoConnections,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := fmt.Sprintf("[Global]\nIngest-Secret=secret\nLog-File=%s\n%s",
				filepath.Join(t.TempDir(), "ingest.log"), tt.targets)
			var v struct{ Global IngestConfig }
			require.NoError(t, LoadConfigBytes(&v, []byte(b)))

			err := v.Global.Verify()
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			conns, err := v.Global.Targets()
			require.NoError(t, err)
			require.Equal(t, tt.want, conns)
		})
	}
}

// Targets skips blank entries even when Verify was not called.
func TestTargetsSkipsBlank(t *testing.T) {
	ic := IngestConfig{
		Cleartext_Backend_Target: []string{"", "10.0.0.1"},
		Encrypted_Backend_Target: []string{" "},
	}
	conns, err := ic.Targets()
	require.NoError(t, err)
	require.Equal(t, []string{"tcp://10.0.0.1:4023"}, conns)

	ic = IngestConfig{Cleartext_Backend_Target: []string{""}}
	_, err = ic.Targets()
	require.ErrorIs(t, err, ErrNoConnections)
}
