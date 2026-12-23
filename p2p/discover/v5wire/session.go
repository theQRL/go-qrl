// Copyright 2020 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package v5wire

import (
	crand "crypto/rand"
	"encoding/binary"
	"time"

	"github.com/theQRL/go-qrl/common/lru"
	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/p2p/qnode"
)

const handshakeTimeout = time.Second

// The SessionCache keeps negotiated encryption keys and
// state for in-progress handshakes in the Discovery v5 wire protocol.
type SessionCache struct {
	sessions   lru.BasicLRU[sessionID, *session]
	handshakes map[sessionID]*Whoareyou
	clock      mclock.Clock

	// hooks for overriding randomness.
	nonceGen     func(uint32) (Nonce, error)
	maskingIVGen func([]byte) error
}

// sessionID identifies a session or handshake.
type sessionID struct {
	id   qnode.ID
	addr string
}

// session contains session information
type session struct {
	writeKey     []byte
	readKey      []byte
	nonceCounter uint32

	// prevReadKey is the read key of the session which this session replaced.
	//
	// Two nodes which start a handshake with each other at the same time both
	// complete it. Each of them then holds the session of the handshake which
	// the other node started, since that one arrived last, and encrypts with it.
	// What it receives is therefore encrypted for the session it started itself,
	// which is the one it has just replaced.
	prevReadKey []byte
}

// keysFlipped returns a copy of s with the read and write keys flipped.
func (s *session) keysFlipped() *session {
	return &session{writeKey: s.readKey, readKey: s.writeKey, nonceCounter: s.nonceCounter}
}

func NewSessionCache(maxItems int, clock mclock.Clock) *SessionCache {
	return &SessionCache{
		sessions:     lru.NewBasicLRU[sessionID, *session](maxItems),
		handshakes:   make(map[sessionID]*Whoareyou),
		clock:        clock,
		nonceGen:     generateNonce,
		maskingIVGen: generateMaskingIV,
	}
}

func generateNonce(counter uint32) (n Nonce, err error) {
	binary.BigEndian.PutUint32(n[:4], counter)
	_, err = crand.Read(n[4:])
	return n, err
}

func generateMaskingIV(buf []byte) error {
	_, err := crand.Read(buf)
	return err
}

// nextNonce creates a nonce for encrypting a message to the given session.
func (sc *SessionCache) nextNonce(s *session) (Nonce, error) {
	s.nonceCounter++
	return sc.nonceGen(s.nonceCounter)
}

// session returns the current session for the given node, if any.
func (sc *SessionCache) session(id qnode.ID, addr string) *session {
	item, _ := sc.sessions.Get(sessionID{id, addr})
	return item
}

// readKey returns the current read key for the given node.
func (sc *SessionCache) readKey(id qnode.ID, addr string) []byte {
	if s := sc.session(id, addr); s != nil {
		return s.readKey
	}
	return nil
}

// prevReadKey returns the read key of the session which the current session of
// the given node replaced, if any.
func (sc *SessionCache) prevReadKey(id qnode.ID, addr string) []byte {
	if s := sc.session(id, addr); s != nil {
		return s.prevReadKey
	}
	return nil
}

// storeNewSession stores new encryption keys in the cache. The read key of the
// session which they replace is kept with them.
func (sc *SessionCache) storeNewSession(id qnode.ID, addr string, s *session) {
	sid := sessionID{id, addr}
	if old, ok := sc.sessions.Get(sid); ok && old != s {
		s.prevReadKey = old.readKey
	}
	sc.sessions.Add(sid, s)
}

// getHandshake gets the handshake challenge we previously sent to the given remote node.
func (sc *SessionCache) getHandshake(id qnode.ID, addr string) *Whoareyou {
	return sc.handshakes[sessionID{id, addr}]
}

// storeSentHandshake stores the handshake challenge sent to the given remote node.
func (sc *SessionCache) storeSentHandshake(id qnode.ID, addr string, challenge *Whoareyou) {
	challenge.sent = sc.clock.Now()
	sc.handshakes[sessionID{id, addr}] = challenge
}

// deleteHandshake deletes handshake data for the given node.
func (sc *SessionCache) deleteHandshake(id qnode.ID, addr string) {
	delete(sc.handshakes, sessionID{id, addr})
}

// handshakeGC deletes timed-out handshakes.
func (sc *SessionCache) handshakeGC() {
	deadline := sc.clock.Now().Add(-handshakeTimeout)
	for key, challenge := range sc.handshakes {
		if challenge.sent < deadline {
			delete(sc.handshakes, key)
		}
	}
}
