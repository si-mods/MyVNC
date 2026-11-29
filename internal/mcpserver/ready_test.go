// SPDX-License-Identifier: GPL-2.0-or-later

package mcpserver

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/viewer"
)

// Input right after a Mac lays out a display is dropped by the Mac, so an
// input call waits for the rest of inputReady instead of reporting ok.
func TestInputWaitsForReady(t *testing.T) {
	shortWaits(t)
	old := inputReady
	inputReady = 200 * time.Millisecond
	t.Cleanup(func() { inputReady = old })

	c := newConn()
	frame(c, 100, 80, [3]byte{9, 9, 9})
	a := &agent{cur: c}

	start := time.Now()
	if _, err := a.input(context.Background(), "click"); err != nil || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("before any display change: %v after %v", err, time.Since(start))
	}

	_, _, st := c.changeDisplay(200, 160, true, func() {
		go func() {
			time.Sleep(10 * time.Millisecond)
			frame(c, 200, 160, [3]byte{0, 90, 0})
			laidSignal(c)
		}()
	})
	if st != laid {
		t.Fatalf("state %d", st)
	}
	back := time.Now() // the layout has answered and settled
	if _, err := a.input(context.Background(), "click"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(back); took < 150*time.Millisecond {
		t.Errorf("input went after %v, before inputReady (%v) had passed", took, inputReady)
	}

	// A server without virtual displays has no gate.
	c2 := newConn()
	frame(c2, 100, 80, [3]byte{9, 9, 9})
	c2.changeDisplay(200, 160, false, func() { frame(c2, 200, 160, [3]byte{0, 90, 0}) })
	start = time.Now()
	if _, err := (&agent{cur: c2}).input(context.Background(), "click"); err != nil || time.Since(start) > 50*time.Millisecond {
		t.Errorf("no virtual display: %v after %v", err, time.Since(start))
	}
}

// A refusal opens the gate at once: nothing was laid out.
func TestInputGateOpensOnRefusal(t *testing.T) {
	shortWaits(t)
	old := inputReady
	inputReady = time.Second
	t.Cleanup(func() { inputReady = old })
	c := newConn()
	frame(c, 100, 80, [3]byte{9, 9, 9})
	_, _, st := c.changeDisplay(200, 160, true, func() { c.mu.Lock(); c.refused++; c.mu.Unlock() })
	start := time.Now()
	c.waitInput(context.Background())
	if st != refusedSize || time.Since(start) > 200*time.Millisecond {
		t.Errorf("state %d, waited %v", st, time.Since(start))
	}
}

// A cancelled request stops waiting at the gate and reports why.
func TestInputWaitCancelled(t *testing.T) {
	shortWaits(t)
	c := newConn()
	g := make(chan struct{}) // a gate that stays shut
	c.gate = g
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.waitInput(ctx); err != context.DeadlineExceeded || time.Since(start) > time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
	close(g)
	if err := c.waitInput(context.Background()); err != nil {
		t.Errorf("open gate: %v", err)
	}
}

// Two connects at once leave one session: the first is closed, not leaked.
func TestConcurrentConnect(t *testing.T) {
	port, _, live := fakeVNCLive(t, 32, 32)
	cs := mcpClient(t, false)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mustOK(t, cs, "connect", map[string]any{"host": "127.0.0.1", "port": port, "security": "none"})
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for live.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := live.Load(); n != 1 {
		t.Errorf("%d sessions stay open, want 1", n)
	}
}

// fakeSilentVNC completes the RFB 3.8 None handshake and never sends a
// framebuffer update, so connect fails in waitFrame.
func fakeSilentVNC(t *testing.T) (port int, live *atomic.Int32) {
	t.Helper()
	live = new(atomic.Int32)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			live.Add(1)
			go func(c net.Conn) {
				defer live.Add(-1)
				defer c.Close()
				read := func(n int) bool {
					b := make([]byte, n)
					_, err := io.ReadFull(c, b)
					return err == nil
				}
				c.Write([]byte("RFB 003.008\n"))
				if !read(12) {
					return
				}
				c.Write([]byte{1, 1})
				if !read(1) {
					return
				}
				c.Write([]byte{0, 0, 0, 0})
				if !read(1) {
					return
				}
				var b bytes.Buffer
				binary.Write(&b, binary.BigEndian, []uint16{32, 32})
				b.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
				binary.Write(&b, binary.BigEndian, uint32(6))
				b.WriteString("silent")
				c.Write(b.Bytes())
				io.Copy(io.Discard, c)
			}(conn)
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, live
}

// If waitFrame fails during connect, the connection must be closed and not
// published to a.cur.
func TestConnectWaitFrameFailureClosesSession(t *testing.T) {
	old := frameWait
	frameWait = 100 * time.Millisecond
	t.Cleanup(func() { frameWait = old })

	port, live := fakeSilentVNC(t)
	a := &agent{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	_, _, err := a.connect(context.Background(), nil, connectIn{Host: "127.0.0.1", Port: port, Security: "none"})
	if err == nil || !strings.Contains(err.Error(), "no_frame") {
		t.Fatalf("connect error = %v, want no_frame", err)
	}
	a.mu.Lock()
	cur := a.cur
	a.mu.Unlock()
	if cur != nil {
		t.Errorf("a.cur = %v, want nil after failed connect", cur)
	}
	deadline := time.Now().Add(2 * time.Second)
	for live.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := live.Load(); n != 0 {
		t.Errorf("%d connections still open after failed connect, want 0", n)
	}
}

// Closing a conn cancels its viewer.Transfers so staged directories are cleaned up.
func TestConnCloseCancelsTransfers(t *testing.T) {
	c := newConn()
	c.xf = viewer.NewTransfers(c.post)
	j := c.xf.Upload([]string{"missing"}, "/tmp")
	c.close()
	c.mu.Lock()
	st := j.State
	c.mu.Unlock()
	if st != viewer.TransferCanceled {
		t.Errorf("transfer state = %v, want TransferCanceled", st)
	}
}

// Context cancellation stops drag promptly and releases the held mouse button.
func TestDragCancelled(t *testing.T) {
	old := dragStepDelay
	dragStepDelay = 200 * time.Millisecond
	t.Cleanup(func() { dragStepDelay = old })

	port, ev := fakeVNC(t, 64, 48)
	a := &agent{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, _, err := a.connect(context.Background(), nil, connectIn{Host: "127.0.0.1", Port: port, Security: "none"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.disconnect(context.Background(), nil, none{}) })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := a.drag(ctx, nil, dragIn{X1: 1, Y1: 2, X2: 50, Y2: 40})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drag err = %v, want DeadlineExceeded", err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("drag took %v to cancel, want < 500ms", took)
	}
	expect(t, ev, "ptr 1 1 2", "ptr 0 1 2")
}

// Context cancellation stops sendKeys promptly between chunks.
func TestSendKeysCancelled(t *testing.T) {
	old := keyChunkDelay
	keyChunkDelay = 200 * time.Millisecond
	t.Cleanup(func() { keyChunkDelay = old })

	port, _ := fakeVNC(t, 64, 48)
	a := &agent{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, _, err := a.connect(context.Background(), nil, connectIn{Host: "127.0.0.1", Port: port, Security: "none"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.disconnect(context.Background(), nil, none{}) })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := a.typeText(ctx, nil, textIn{Text: strings.Repeat("a", 500)})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("typeText err = %v, want DeadlineExceeded", err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("typeText took %v to cancel, want < 500ms", took)
	}
}

// clipboardGet returns promptly when ctx is cancelled or the session closes.
func TestClipboardGetCancelledAndClosed(t *testing.T) {
	port, _ := fakeVNC(t, 64, 48)
	a := &agent{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, _, err := a.connect(context.Background(), nil, connectIn{Host: "127.0.0.1", Port: port, Security: "none"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.disconnect(context.Background(), nil, none{}) })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := a.clipboardGet(ctx, nil, none{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("clipboardGet cancel err = %v, want DeadlineExceeded", err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("clipboardGet took %v to cancel, want < 500ms", took)
	}

	go func() {
		time.Sleep(50 * time.Millisecond)
		a.disconnect(context.Background(), nil, none{})
	}()
	start = time.Now()
	_, _, err := a.clipboardGet(context.Background(), nil, none{})
	if err == nil || !strings.Contains(err.Error(), "not_connected") {
		t.Fatalf("clipboardGet on close err = %v, want not_connected", err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("clipboardGet took %v after close, want < 500ms", took)
	}
}
