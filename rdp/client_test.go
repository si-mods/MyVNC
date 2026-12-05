// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"image"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

type testHandler struct {
	mu       sync.Mutex
	w, h     int
	updates  int
	clip     string
	updated  chan struct{}
	clipCh   chan string
	resized  chan image.Point
}

func newTestHandler() *testHandler {
	return &testHandler{
		updated: make(chan struct{}, 4),
		clipCh:  make(chan string, 4),
		resized: make(chan image.Point, 4),
	}
}

func (h *testHandler) Resize(w, hgt int) {
	h.mu.Lock()
	h.w, h.h = w, hgt
	h.mu.Unlock()
	select {
	case h.resized <- image.Pt(w, hgt):
	default:
	}
}
func (h *testHandler) Updated(image.Rectangle) {}
func (h *testHandler) UpdateDone() {
	h.mu.Lock()
	h.updates++
	h.mu.Unlock()
	select {
	case h.updated <- struct{}{}:
	default:
	}
}
func (h *testHandler) Cursor(*image.RGBA, image.Point) {}
func (h *testHandler) Bell()                           {}
func (h *testHandler) Clipboard(s string) {
	h.mu.Lock()
	h.clip = s
	h.mu.Unlock()
	select {
	case h.clipCh <- s:
	default:
	}
}
func (h *testHandler) Name(string) {}

func makeSelfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mock-rdp"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

func readTPKTServer(t *testing.T, conn net.Conn) []byte {
	t.Helper()
	hdr := make([]byte, 4)
	if _, err := readFullConn(conn, hdr); err != nil {
		t.Fatalf("server read TPKT hdr: %v", err)
	}
	n := int(hdr[2])<<8 | int(hdr[3])
	body := make([]byte, n-4)
	if _, err := readFullConn(conn, body); err != nil {
		t.Fatalf("server read TPKT body: %v", err)
	}
	return body
}

func readFullConn(conn net.Conn, buf []byte) (int, error) {
	off := 0
	for off < len(buf) {
		n, err := conn.Read(buf[off:])
		if n > 0 {
			off += n
		}
		if err != nil {
			return off, err
		}
	}
	return off, nil
}

func buildMockMCSConnectResponse(ioChannel uint16, channelIDs []uint16) []byte {
	// Server data blocks: SC_CORE, SC_SECURITY (0), SC_NET.
	w := newWireWriter(64)
	// SC_CORE
	w.u16le(0x0C01)
	w.u16le(12)
	w.u32le(0x00080004)
	w.u32le(uint32(ProtoSSL))
	// SC_SECURITY
	w.u16le(0x0C02)
	w.u16le(12)
	w.u32le(0)
	w.u32le(0)
	// SC_NET
	w.u16le(0x0C03)
	w.u16le(uint16(8 + 2*len(channelIDs)))
	w.u16le(ioChannel)
	w.u16le(uint16(len(channelIDs)))
	for _, id := range channelIDs {
		w.u16le(id)
	}
	blocks := w.data

	// GCC Conference Create Response
	var gccResp []byte
	gccResp = append(gccResp, 0x14) // choice: conferenceCreateResponse
	gccResp = append(gccResp, perInteger16(1001, 1001)...)
	gccResp = append(gccResp, 0x01, 0x01) // tag (1 byte = 1)
	gccResp = append(gccResp, 0x00)       // result = 0
	gccResp = append(gccResp, 0x01)       // number of sets = 1
	gccResp = append(gccResp, 0xC0)       // choice
	gccResp = append(gccResp, perOctetString([]byte("McDn"), 4)...)
	gccResp = append(gccResp, perLength(len(blocks))...)
	gccResp = append(gccResp, blocks...)

	var gcc []byte
	gcc = append(gcc, 0x00)
	gcc = append(gcc, perObjectIdentifier(perT124Identifier)...)
	gcc = append(gcc, perLength(len(gccResp))...)
	gcc = append(gcc, gccResp...)

	// MCS Connect-Response [APPLICATION 102]
	body := append(asn1Enumerated(0), asn1Integer(0)...)
	body = append(body, asn1Sequence(asn1Integer(34))...)
	body = append(body, asn1OctetString(gcc)...)
	return asn1Element(tagApplication(102), body)
}

func buildMockDemandActive(shareID uint32, w, h int) []byte {
	// Minimal capability sets: General (fast-path output), Bitmap (w x h, 32bpp), Input (fast-path + unicode).
	var caps []byte
	// General (0x0001)
	g := newWireWriter(24)
	g.u16le(0x0001)
	g.u16le(24)
	g.zeros(10)
	g.u16le(0x0001) // FASTPATH_OUTPUT_SUPPORTED
	g.zeros(8)
	caps = append(caps, g.data...)

	// Bitmap (0x0002)
	bm := newWireWriter(16)
	bm.u16le(0x0002)
	bm.u16le(16)
	bm.u16le(32)
	bm.zeros(6)
	bm.u16le(uint16(w))
	bm.u16le(uint16(h))
	caps = append(caps, bm.data...)

	// Input (0x000D)
	in := newWireWriter(8)
	in.u16le(0x000D)
	in.u16le(8)
	in.u16le(0x0018) // FASTPATH_INPUT | UNICODE
	in.u16le(0)
	caps = append(caps, in.data...)

	desc := []byte("RDP\x00")
	body := newWireWriter(len(caps) + 32)
	body.u32le(shareID)
	body.u16le(uint16(len(desc)))
	body.u16le(uint16(len(caps) + 4))
	body.bytes(desc)
	body.u16le(3)
	body.u16le(0)
	body.bytes(caps)
	return shareControlPDU(shareCtrlDemandActive, shareServerChannel, body.data)
}

func mcsSendDataIndicationPDU(channel uint16, payload []byte) []byte {
	w := newWireWriter(len(payload) + 12)
	w.u8(26 << 2) // SendDataIndication
	w.u16be(shareServerChannel)
	w.u16be(channel)
	w.u8(0x70)
	w.bytes(perLength(len(payload)))
	w.bytes(payload)
	return w.data
}

func TestClientEndToEndSession(t *testing.T) {
	cert := makeSelfSignedCert(t)
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	defer serverPipe.Close()

	const (
		desktopW  = 32
		desktopH  = 16
		ioCh      = 1003
		clipCh    = 1004
		dynCh     = 1005
		userCh    = 1007
		shareID   = 0x000103EA
	)

	inputReceived := make(chan []byte, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		// 1. X.224 Connection Request -> Confirm (TLS)
		_ = readTPKTServer(t, serverPipe)
		confirm := []byte{14, 0xD0, 0, 0, 0, 0, 0, 0x02, 0x00, 8, 0, byte(ProtoSSL), 0, 0, 0}
		_, _ = serverPipe.Write(tpktWrap(confirm))

		// 2. Upgrade to TLS
		tlsSrv := tls.Server(serverPipe, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err := tlsSrv.Handshake(); err != nil {
			t.Errorf("server TLS handshake: %v", err)
			return
		}
		defer tlsSrv.Close()

		// 3. MCS Connect Initial -> Connect Response
		_ = readTPKTServer(t, tlsSrv)
		_, _ = tlsSrv.Write(x224Data(buildMockMCSConnectResponse(ioCh, []uint16{clipCh, dynCh})))

		// 4. ErectDomain + AttachUser -> AttachUserConfirm
		_ = readTPKTServer(t, tlsSrv)
		_ = readTPKTServer(t, tlsSrv)
		attachConfirm := []byte{(11 << 2) | 0x02, 0x00}
		attachConfirm = append(attachConfirm, perInteger16(userCh, mcsUserIDBase)...)
		_, _ = tlsSrv.Write(x224Data(attachConfirm))

		// 5. ChannelJoin x4 (user, io, clip, dyn)
		for _, ch := range []uint16{userCh, ioCh, clipCh, dynCh} {
			_ = readTPKTServer(t, tlsSrv)
			joinConf := newWireWriter(8)
			joinConf.u8((15 << 2) | 0x02)
			joinConf.u8(0)
			joinConf.u16be(userCh - mcsUserIDBase)
			joinConf.u16be(ch)
			joinConf.u16be(ch)
			_, _ = tlsSrv.Write(x224Data(joinConf.data))
		}

		// 6. ClientInfo -> Licensing(done) + DemandActive
		_ = readTPKTServer(t, tlsSrv)
		lic := newWireWriter(16)
		lic.u16le(0x0080)
		lic.u16le(0)
		lic.u8(0xFF) // ERROR_ALERT
		lic.u8(0)
		lic.u16le(8)
		lic.u32le(0x00000007) // STATUS_VALID_CLIENT
		_, _ = tlsSrv.Write(x224Data(mcsSendDataIndicationPDU(ioCh, lic.data)))
		_, _ = tlsSrv.Write(x224Data(mcsSendDataIndicationPDU(ioCh, buildMockDemandActive(shareID, desktopW, desktopH))))

		// 7. Read ConfirmActive + Synchronize + Cooperate + RequestControl + FontList
		for range 5 {
			_ = readTPKTServer(t, tlsSrv)
		}
		// Send FontMap -> session becomes active; client immediately sends Synchronize input.
		fontMap := shareDataPDU(shareDataFontMap, shareID, shareServerChannel, make([]byte, 8))
		_, _ = tlsSrv.Write(x224Data(mcsSendDataIndicationPDU(ioCh, fontMap)))
		syncBuf := make([]byte, 64)
		_, _ = tlsSrv.Read(syncBuf)

		// 8. Send a Fast-Path Planar 32bpp bitmap update filling (0,0)-(desktopW,desktopH) with green.
		rgba := make([]byte, desktopW*desktopH*4)
		for i := 0; i < len(rgba); i += 4 {
			rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = 0x10, 0xE0, 0x20, 0xFF
		}
		planar := encodePlanarRGBA(rgba, desktopW, desktopH, true)

		bmUpdate := newWireWriter(len(planar) + 32)
		bmUpdate.u16le(0x0001) // UPDATETYPE_BITMAP
		bmUpdate.u16le(1)      // count
		bmUpdate.u16le(0)
		bmUpdate.u16le(0)
		bmUpdate.u16le(desktopW - 1)
		bmUpdate.u16le(desktopH - 1)
		bmUpdate.u16le(desktopW)
		bmUpdate.u16le(desktopH)
		bmUpdate.u16le(32)
		bmUpdate.u16le(0x0001 | 0x0400) // BITMAP_COMPRESSION | NO_BITMAP_COMPRESSION_HDR
		bmUpdate.u16le(uint16(len(planar)))
		bmUpdate.bytes(planar)

		fpUpdate := newWireWriter(bmUpdate.len() + 8)
		fpUpdate.u8(0x01) // code=1 (bitmap), frag=0
		fpUpdate.u16le(uint16(bmUpdate.len()))
		fpUpdate.bytes(bmUpdate.data)

		totalLen := 2 + fpUpdate.len()
		fpPDU := newWireWriter(totalLen + 1)
		fpPDU.u8(0x00) // fast-path action=0
		if totalLen > 0x7F {
			totalLen++
			fpPDU.u8(0x80 | byte(totalLen>>8))
			fpPDU.u8(byte(totalLen & 0xFF))
		} else {
			fpPDU.u8(byte(totalLen))
		}
		fpPDU.bytes(fpUpdate.data)
		_, _ = tlsSrv.Write(fpPDU.data)

		// 9. Read fast-path input sent by client, then keep reading until client closes.
		buf := make([]byte, 256)
		n, err := tlsSrv.Read(buf)
		if err == nil && n > 0 {
			inputReceived <- buf[:n]
		}
		for {
			if _, err := tlsSrv.Read(buf); err != nil {
				return
			}
		}
	}()

	h := newTestHandler()
	certChecked := false
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := Dial(ctx, "mock-rdp:3389", Options{
		Host:          "mock-rdp",
		DesktopWidth:  desktopW,
		DesktopHeight: desktopH,
		Clipboard:     true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientPipe, nil
		},
		VerifyCertificate: func(certs []*x509.Certificate, _ error) error {
			certChecked = len(certs) == 1
			return nil
		},
	}, h)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if !certChecked {
		t.Fatalf("VerifyCertificate was not called")
	}
	if client.Protocol() != ProtoSSL {
		t.Fatalf("Protocol = %v, want ProtoSSL", client.Protocol())
	}

	runErr := make(chan error, 1)
	go func() { runErr <- client.Run() }()

	select {
	case <-h.updated:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for bitmap update")
	}

	px := client.Framebuffer().RGBAAt(5, 5)
	if px.R != 0x10 || px.G != 0xE0 || px.B != 0x20 || px.A != 0xFF {
		t.Fatalf("fb pixel(5,5) = %+v, want (10,e0,20,ff)", px)
	}

	if err := client.KeyEventCode(0x1E, 'a', true); err != nil {
		t.Fatalf("KeyEventCode: %v", err)
	}
	select {
	case b := <-inputReceived:
		if len(b) == 0 || b[0]&0x03 != 0 {
			t.Fatalf("unexpected fast-path input bytes: %x", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for client input")
	}

	_ = client.Close()
	<-serverDone
	if err := <-runErr; err != nil {
		t.Fatalf("Run after Close: %v", err)
	}
}
