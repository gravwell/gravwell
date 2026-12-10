/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package rpc implements the websocket transport that a dynamic ingester uses to talk to
// a Gravwell webserver.  A client dials the route handler, both ends authenticate against
// a shared token, and the connection is then used for RPC in either direction.
//
// # Authentication
//
// The shared token is never transmitted, in any form, in either direction.  It is used
// only as an HMAC-SHA256 key over nonces that both sides contribute to:
//
//	C -> S  clientHello     version, client nonce, ingester UUID and class
//	S -> C  serverChallenge server nonce and the server's proof
//	C -> S  clientResponse  the client's proof
//	S -> C  authResult      accepted or not, and when accepted a proof of the verdict
//
// Authentication is mutual.  The server proves knowledge of the token first, so a client
// that has been pointed at an impostor never hands over a proof of its own, which is the
// direction that matters here: the client accepts configuration from whatever it connects
// to.  The two proofs are computed over distinct labels so neither can be reflected back
// at its sender, and both cover the whole handshake, so a client cannot claim an identity
// other than the one it authenticated with.  Both nonces are fresh per connection, so a
// captured proof is worthless on any other connection.
//
// # After the handshake
//
// A proof on its own only shows that somebody holding the token answered this exchange.
// It does not show that the endpoint the client is talking to is that somebody: the
// server answers any hello with a valid proof, so an endpoint without the token can pass
// the client's hello to the real server and hand the answer back, then claim the verdict
// and start calling methods itself.  Nothing in a challenge/response over a plaintext
// transport can stop the relay, so the handshake instead derives a key for each direction
// from the token and both nonces, and everything after the handshake is bound to it:
//
//   - the verdict carries a proof of its own, so only the token holder can say "accepted"
//   - every frame carries a per-direction sequence number and an HMAC over that number
//     and the frame, so a frame cannot be injected, replayed, reordered or moved to the
//     other direction or to another connection
//
// An endpoint that relays the handshake can therefore read the session, which it could on
// a ws:// connection anyway, and can cut it off, but it cannot say anything in it.
//
// # What this does not protect against
//
// A challenge/response over a shared secret cannot hide a weak secret.  Anyone who can
// reach the route can collect one (nonce, nonce, proof) triple and grind it offline
// against a dictionary, and the same is true of a rogue server collecting a client proof.
// So the token must be high entropy, treated as a credential rather than a password, and
// the connection should be TLS.  This handshake authenticates the peer, it does not
// encrypt the session, and everything after it, including the configurations themselves,
// is plaintext on a ws:// connection.  Use wss:// anywhere the network is not trusted.
//
// If tokens chosen by humans ever have to be supported, the fix is a password
// authenticated key exchange rather than a bigger hash here.
package rpc

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"uuid"
)

const (
	// ProtocolVersion is the wire version.  A mismatch is refused at the hello rather
	// than risking a subtly different handshake on either side.
	//
	// Version 2 authenticates the verdict and every frame after the handshake.  A version
	// 1 peer is refused rather than accommodated: its frames carry no MAC, and accepting
	// them is the relay this version exists to close.
	ProtocolVersion int = 2

	// DefaultPath is the route the handler is expected to be mounted on.
	DefaultPath string = `/api/dynamic/rpc` // TODO FIXME - figure out where this should actually live

	// MethodPing is answered by both ends automatically and is how liveness is checked.
	// The websocket library in use here does not expose ping control frames, so this
	// stands in for them.
	MethodPing string = `ping`

	// nonceLen is the size of each side's nonce.  Both are required to be exactly this
	// long, a short nonce from a peer is a protocol violation rather than something to
	// accommodate.
	nonceLen int = 32

	// the two proof labels keep the directions distinct.  Without them the server's
	// proof and the client's proof would be the same value and either side could simply
	// reflect what it was given.  The version is in the label so a proof made for one
	// version is never accepted by another.
	serverProofLabel string = `gravwell dynamic rpc server proof v2`
	clientProofLabel string = `gravwell dynamic rpc client proof v2`

	// resultProofLabel covers the verdict.  Without it an endpoint that relayed the
	// handshake could assert "accepted" itself.
	resultProofLabel string = `gravwell dynamic rpc result proof v2`

	// one key per direction, so a frame captured going one way cannot be played back the
	// other way
	clientKeyLabel string = `gravwell dynamic rpc client to server key v2`
	serverKeyLabel string = `gravwell dynamic rpc server to client key v2`

	// frameHeaderLen is the sequence number and MAC in front of every frame's body.
	frameHeaderLen int = 8 + sha256.Size

	// handshakeMaxPayload caps each handshake message.  They are a few hundred bytes at
	// most, and the server reads the hello before anyone has proven anything, so the
	// session's limit, sized for configurations, would let any peer that can reach the
	// route make it buffer and decode megabytes per connection.
	handshakeMaxPayload int = 16 * 1024
)

var (
	ErrBadVersion      = errors.New("unsupported protocol version")
	ErrBadNonce        = errors.New("invalid nonce")
	ErrAuthFailed      = errors.New("authentication failed")
	ErrEmptyToken      = errors.New("empty authentication token")
	ErrEmptyMethod     = errors.New("empty method name")
	ErrUnknownMethod   = errors.New("unknown method")
	ErrSessionClosed   = errors.New("session is closed")
	ErrDuplicateMethod = errors.New("method already registered")
	ErrBadFrame        = errors.New("frame failed authentication")
)

// clientHello opens the handshake.  The identity it carries is unauthenticated at this
// point, it is bound into both proofs so that by the end of the handshake it is not.
type clientHello struct {
	Version int
	Nonce   []byte
	ID      uuid.UUID `json:",omitzero"`
	Class   string    `json:",omitempty"`
}

// serverChallenge answers a hello with the server's own nonce and its proof.
type serverChallenge struct {
	Version int
	Nonce   []byte
	Proof   []byte
}

// clientResponse closes the loop with the client's proof.
type clientResponse struct {
	Proof []byte
}

// authResult is the server's verdict.  A rejected client is told only that it failed,
// never which part of the handshake was wrong.
type authResult struct {
	OK    bool
	Error string `json:",omitempty"`
	// Proof is set on an acceptance only.  A rejection carries none, there is nothing an
	// impostor gains by forging one.
	Proof []byte `json:",omitempty"`
}

// proof computes one side's challenge response.
//
// The token is the HMAC key, so it is never on the wire and never recoverable from what
// is.  Every variable length input is length prefixed, so no two different handshakes can
// be made to hash the same bytes by shuffling a class name into a nonce.
func proof(token, label string, clientNonce, serverNonce []byte, id uuid.UUID, class string) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	writeChunk(mac, []byte(label))
	writeChunk(mac, clientNonce)
	writeChunk(mac, serverNonce)
	writeChunk(mac, id[:])
	writeChunk(mac, []byte(class))
	return mac.Sum(nil)
}

// sessionKeys are the two keys a session authenticates its frames with.  send is the key
// for this end's direction and recv the peer's, so the two ends hold the same pair the
// other way around.
type sessionKeys struct {
	send, recv []byte
}

// deriveKeys computes both directions' keys for a handshake.  They are computed exactly
// the way a proof is, under labels of their own, so they inherit the same binding to the
// token, both nonces and the identity.
func deriveKeys(token string, clientNonce, serverNonce []byte, id uuid.UUID, class string, client bool) sessionKeys {
	c2s := proof(token, clientKeyLabel, clientNonce, serverNonce, id, class)
	s2c := proof(token, serverKeyLabel, clientNonce, serverNonce, id, class)
	if client {
		return sessionKeys{send: c2s, recv: s2c}
	}
	return sessionKeys{send: s2c, recv: c2s}
}

// sealFrame prefixes a frame body with its sequence number and the MAC over both.
func sealFrame(key []byte, seq uint64, body []byte) []byte {
	out := make([]byte, frameHeaderLen, frameHeaderLen+len(body))
	binary.BigEndian.PutUint64(out[:8], seq)
	copy(out[8:frameHeaderLen], frameMAC(key, out[:8], body))
	return append(out, body...)
}

// openFrame checks a frame against the sequence number it has to carry and returns its
// body.  Any frame that is short, out of order or carries the wrong MAC is refused the
// same way, there is nothing to learn from which check it failed.
func openFrame(key []byte, seq uint64, frame []byte) (body []byte, err error) {
	if len(frame) < frameHeaderLen {
		return nil, ErrBadFrame
	}
	body = frame[frameHeaderLen:]
	if !hmac.Equal(frameMAC(key, frame[:8], body), frame[8:frameHeaderLen]) {
		return nil, ErrBadFrame
	}
	if binary.BigEndian.Uint64(frame[:8]) != seq {
		return nil, ErrBadFrame
	}
	return body, nil
}

func frameMAC(key, seq, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(seq)
	mac.Write(body)
	return mac.Sum(nil)
}

// writeChunk writes a length prefixed chunk into the MAC.  hash.Hash never returns an
// error from Write, so there is nothing to check.
func writeChunk(h hash.Hash, b []byte) {
	var l [8]byte
	binary.BigEndian.PutUint64(l[:], uint64(len(b)))
	h.Write(l[:])
	h.Write(b)
}

// newNonce returns a fresh nonce.  A failure here means the system entropy source is
// broken, which is fatal to the handshake rather than something to work around.
func newNonce() (b []byte, err error) {
	b = make([]byte, nonceLen)
	if _, err = rand.Read(b); err != nil {
		err = fmt.Errorf("failed to generate nonce %w", err)
		b = nil
	}
	return
}

// validNonce reports whether a peer supplied nonce is the right size.
func validNonce(b []byte) bool {
	return len(b) == nonceLen
}

// msgType distinguishes the two things that travel over an authenticated session.
type msgType uint8

const (
	msgRequest  msgType = 1
	msgResponse msgType = 2
)

// message is the RPC envelope.  Requests and responses share one envelope because the
// session is symmetric, either end may call the other.
type message struct {
	Type   msgType
	ID     uint64
	Method string          `json:",omitempty"`
	Params json.RawMessage `json:",omitempty"`
	Error  string          `json:",omitempty"`
	Result json.RawMessage `json:",omitempty"`
}

// RemoteError is returned by Call when the peer ran the method and the method failed.
// It is distinct from a transport error so that a caller can tell "the other end said no"
// apart from "the other end is gone".
type RemoteError struct {
	Method  string
	Message string
}

func (re RemoteError) Error() string {
	return fmt.Sprintf("remote method %s failed: %s", re.Method, re.Message)
}
