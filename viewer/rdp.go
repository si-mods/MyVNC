// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"context"

	"github.com/si-mods/MyVNC/rdp"
)

// ConnectRDP dials an RDP server using the pure-Go cross-platform RDP stack
// and returns a Session backed by it. post runs UI-thread callbacks.
func ConnectRDP(ctx context.Context, addr string, opt rdp.Options, post func(func())) (*Session, error) {
	s := &Session{
		post:      post,
		free:      make(chan struct{}, 1),
		videoFree: make(chan struct{}, 2),
		wake:      make(chan struct{}, 1),
		done:      make(chan struct{}),
		rdpScale:  opt.DesktopScaleFactor,
	}
	s.free <- struct{}{}
	s.videoFree <- struct{}{}
	s.videoFree <- struct{}{}
	s.n.encoding.Store(-1)

	c, err := rdp.Dial(ctx, addr, opt, s)
	if err != nil {
		return nil, err
	}
	s.rdpClient.Store(c)
	s.encrypted.Store(c.Encrypted())
	go s.writer()
	return s, nil
}

// IsRDP reports whether this Session is backed by the pure-Go RDP client.
func (s *Session) IsRDP() bool {
	return s.rdpClient.Load() != nil
}

// SecurityKind returns a human-readable security/protocol label for RDP or
// Mac Companion sessions, or "" for RFB sessions (which use SecTypeName(SecurityType())).
func (s *Session) SecurityKind() string {
	if rc := s.rdpClient.Load(); rc != nil {
		return "RDP · " + rc.Protocol().String()
	}
	if s.compClient.Load() != nil {
		return "Companion · TLS 1.3"
	}
	return ""
}
