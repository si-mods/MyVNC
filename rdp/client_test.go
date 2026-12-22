// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"image"
	"io"
	"log/slog"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

type testHandler struct {
	mu      sync.Mutex
	w, h    int
	updates int
	clip    string
	updated chan struct{}
	clipCh  chan string
	resized chan image.Point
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

func buildMockMCSConnectResponse(ioChannel uint16, channelIDs []uint16, extraBlocks ...[]byte) []byte {
	// Server data blocks: SC_CORE, SC_SECURITY (0), SC_NET, then extraBlocks.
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
	for _, b := range extraBlocks {
		w.bytes(b)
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
		desktopW = 32
		desktopH = 16
		ioCh     = 1003
		clipCh   = 1004
		dynCh    = 1005
		userCh   = 1007
		shareID  = 0x000103EA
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

func readDERCredSSP(t *testing.T, conn net.Conn) credSSPRequest {
	t.Helper()
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		msg, ok, err := nextDERFrame(&buf)
		if err != nil {
			t.Fatalf("nextDERFrame: %v", err)
		}
		if ok {
			req, err := decodeCredSSPRequest(msg)
			if err != nil {
				t.Fatalf("decodeCredSSPRequest: %v", err)
			}
			return req
		}
		n, err := conn.Read(tmp)
		if err != nil {
			t.Fatalf("read CredSSP: %v", err)
		}
		buf = append(buf, tmp[:n]...)
	}
}

func buildMockNTLMChallenge(srvChal []byte, computer string, flags ntlmFlags) []byte {
	av := newWireWriter(64)
	compUTF16 := encodeUTF16LE(computer)
	av.u16le(uint16(avNBComputerName))
	av.u16le(uint16(len(compUTF16)))
	av.bytes(compUTF16)
	var ft [8]byte
	binary.LittleEndian.PutUint64(ft[:], windowsFileTime(time.Unix(1700000000, 0)))
	av.u16le(uint16(avTimestamp))
	av.u16le(8)
	av.bytes(ft[:])
	av.u32le(0) // MsvAvEOL

	const headerLen = 56
	w := newWireWriter(headerLen + av.len())
	w.bytes(ntlmSignature)
	w.u32le(2)
	w.u16le(0)
	w.u16le(0)
	w.u32le(headerLen)
	w.u32le(uint32(flags))
	w.bytes(srvChal)
	w.zeros(8)
	w.u16le(uint16(av.len()))
	w.u16le(uint16(av.len()))
	w.u32le(headerLen)
	w.bytes(ntlmVersion)
	w.bytes(av.data)
	return w.data
}

func ntlmField(msg []byte, off int) []byte {
	ln := int(binary.LittleEndian.Uint16(msg[off : off+2]))
	ptr := int(binary.LittleEndian.Uint32(msg[off+4 : off+8]))
	return msg[ptr : ptr+ln]
}

func TestClientEmptyPasswordNLAAfterPrompt(t *testing.T) {
	cert := makeSelfSignedCert(t)
	pubKey, err := certSubjectPublicKey(cert.Certificate[0])
	if err != nil {
		t.Fatalf("certSubjectPublicKey: %v", err)
	}

	const (
		desktopW = 32
		desktopH = 16
		ioCh     = 1003
		dynCh    = 1005
		userCh   = 1007
		shareID  = 0x000103EC
	)

	var dialCount int
	var gotProtocols []uint32
	var mu sync.Mutex
	serverDone := make(chan struct{}, 2)

	dialFn := func(ctx context.Context, network, addr string) (net.Conn, error) {
		cPipe, sPipe := net.Pipe()
		mu.Lock()
		dialCount++
		attempt := dialCount
		mu.Unlock()

		go func() {
			defer func() {
				_ = sPipe.Close()
				serverDone <- struct{}{}
			}()

			// Read X.224 Connection Request and extract RDP_NEG_REQ requestedProtocols.
			body := readTPKTServer(t, sPipe)
			if len(body) < 8 {
				t.Errorf("attempt %d: short X.224 body %d", attempt, len(body))
				return
			}
			reqProtos := binary.LittleEndian.Uint32(body[len(body)-4:])
			mu.Lock()
			gotProtocols = append(gotProtocols, reqProtos)
			mu.Unlock()

			if attempt == 1 {
				// First dial had empty password and no prompt yet -> demand CredSSP (NLA).
				fail := []byte{14, 0xD0, 0, 0, 0, 0, 0, 0x03, 0x00, 8, 0, byte(NegHybridRequired), 0, 0, 0}
				_, _ = sPipe.Write(tpktWrap(fail))
				return
			}

			// Second dial must offer ProtoHybrid | ProtoHybridEx after PasswordFunc returned ("PC", "", nil).
			if SecurityProtocol(reqProtos)&(ProtoHybrid|ProtoHybridEx) == 0 {
				t.Errorf("attempt %d: requested protocols %#x did not offer NLA", attempt, reqProtos)
				return
			}
			confirm := []byte{14, 0xD0, 0, 0, 0, 0, 0, 0x02, 0x00, 8, 0, byte(ProtoHybridEx), 0, 0, 0}
			_, _ = sPipe.Write(tpktWrap(confirm))

			tlsSrv := tls.Server(sPipe, &tls.Config{Certificates: []tls.Certificate{cert}})
			if err := tlsSrv.Handshake(); err != nil {
				t.Errorf("server TLS handshake: %v", err)
				return
			}
			defer tlsSrv.Close()

			// CredSSP Step 1 -> Step 2
			req1 := readDERCredSSP(t, tlsSrv)
			if len(req1.negoToken) == 0 {
				t.Errorf("step 1 missing negoToken")
				return
			}
			flags := ntlmFlagUnicode | ntlmFlagNTLM | ntlmFlagExtendedSessionSecurity |
				ntlmFlagKey128 | ntlmFlagKeyExchange | ntlmFlagSign | ntlmFlagSeal | ntlmFlagTargetInfo
			srvChal := []byte{1, 2, 3, 4, 5, 6, 7, 8}
			chalMsg := buildMockNTLMChallenge(srvChal, "PC", flags)
			_, _ = tlsSrv.Write(credSSPRequest{version: credSSPVersion, negoToken: chalMsg}.encode())

			// CredSSP Step 3: verify NTLMv2 empty-password key derivation + pubKeyAuth
			req3 := readDERCredSSP(t, tlsSrv)
			authMsg := req3.negoToken
			gotUser := decodeUTF16LE(ntlmField(authMsg, 36))
			if gotUser != "PC" {
				t.Errorf("NTLM user = %q, want PC", gotUser)
				return
			}
			ntResp := ntlmField(authMsg, 20)
			encSessKey := ntlmField(authMsg, 52)
			responseKey := ntowfv2("", "PC", "")
			keyExchKey := hmacMD5(responseKey, ntResp[:16])
			exportedKey := newRC4(keyExchKey).process(encSessKey)

			srvNTLM := newNTLMClient("PC", "", "", "")
			srvNTLM.deriveKeys(exportedKey, flags)
			srvNTLM.serverSigningKey, srvNTLM.clientSigningKey = srvNTLM.clientSigningKey, srvNTLM.serverSigningKey
			srvNTLM.serverSealing, srvNTLM.clientSealing = srvNTLM.clientSealing, srvNTLM.serverSealing

			opened, err := srvNTLM.unseal(req3.pubKeyAuth)
			if err != nil {
				t.Errorf("unseal pubKeyAuth: %v", err)
				return
			}
			wantBinding := credSSPClientKeyBinding(pubKey, req3.clientNonce, req3.version)
			if !bytes.Equal(opened, wantBinding) {
				t.Errorf("pubKeyAuth binding mismatch")
				return
			}

			// CredSSP Step 4: send sealed server binding
			srvBinding, err := srvNTLM.seal(credSSPExpectedServerKeyBinding(pubKey, req3.clientNonce, req3.version))
			if err != nil {
				t.Errorf("seal server binding: %v", err)
				return
			}
			_, _ = tlsSrv.Write(credSSPRequest{version: req3.version, pubKeyAuth: srvBinding}.encode())

			// CredSSP Step 5: verify empty-password TSPasswordCreds
			req5 := readDERCredSSP(t, tlsSrv)
			creds, err := srvNTLM.unseal(req5.authInfo)
			if err != nil {
				t.Errorf("unseal authInfo: %v", err)
				return
			}
			if !bytes.Equal(creds, credSSPPasswordCredentials("", "PC", "")) {
				t.Errorf("authInfo did not carry empty-password credentials for PC")
				return
			}

			// ProtoHybridEx EarlyUserAuthResult = 0 (success)
			_, _ = tlsSrv.Write([]byte{0, 0, 0, 0})

			// MCS + activation handshake so Dial returns a live session.
			_ = readTPKTServer(t, tlsSrv)
			_, _ = tlsSrv.Write(x224Data(buildMockMCSConnectResponse(ioCh, []uint16{dynCh})))
			_ = readTPKTServer(t, tlsSrv)
			_ = readTPKTServer(t, tlsSrv)
			attachConfirm := append([]byte{(11 << 2) | 0x02, 0x00}, perInteger16(userCh, mcsUserIDBase)...)
			_, _ = tlsSrv.Write(x224Data(attachConfirm))
			for _, ch := range []uint16{userCh, ioCh, dynCh} {
				_ = readTPKTServer(t, tlsSrv)
				joinConf := newWireWriter(8)
				joinConf.u8((15 << 2) | 0x02)
				joinConf.u8(0)
				joinConf.u16be(userCh - mcsUserIDBase)
				joinConf.u16be(ch)
				joinConf.u16be(ch)
				_, _ = tlsSrv.Write(x224Data(joinConf.data))
			}
			_ = readTPKTServer(t, tlsSrv)
			lic := newWireWriter(16)
			lic.u16le(0x0080)
			lic.u16le(0)
			lic.u8(0xFF)
			lic.u8(0)
			lic.u16le(8)
			lic.u32le(0x00000007)
			_, _ = tlsSrv.Write(x224Data(mcsSendDataIndicationPDU(ioCh, lic.data)))
			_, _ = tlsSrv.Write(x224Data(mcsSendDataIndicationPDU(ioCh, buildMockDemandActive(shareID, desktopW, desktopH))))
			for range 5 {
				_ = readTPKTServer(t, tlsSrv)
			}
			fontMap := shareDataPDU(shareDataFontMap, shareID, shareServerChannel, make([]byte, 8))
			_, _ = tlsSrv.Write(x224Data(mcsSendDataIndicationPDU(ioCh, fontMap)))
			_, _ = io.Copy(io.Discard, tlsSrv)
		}()
		return cPipe, nil
	}

	prompted := 0
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := Dial(ctx, "mock-rdp:3389", Options{
		Host:          "mock-rdp",
		DesktopWidth:  desktopW,
		DesktopHeight: desktopH,
		DialContext:   dialFn,
		PasswordFunc: func() (string, string, error) {
			prompted++
			return "PC", "", nil
		},
		VerifyCertificate: func([]*x509.Certificate, error) error { return nil },
	}, newTestHandler())
	if err != nil {
		t.Fatalf("Dial with empty-password NLA failed: %v", err)
	}
	if prompted != 1 {
		t.Errorf("PasswordFunc called %d times, want 1", prompted)
	}
	if client.Protocol() != ProtoHybridEx {
		t.Errorf("Protocol = %v, want ProtoHybridEx", client.Protocol())
	}
	mu.Lock()
	protos := append([]uint32(nil), gotProtocols...)
	mu.Unlock()
	if len(protos) != 2 || SecurityProtocol(protos[0]) != ProtoSSL || SecurityProtocol(protos[1])&(ProtoHybrid|ProtoHybridEx) == 0 {
		t.Errorf("negotiated protocols per dial = %#x, want [ProtoSSL, NLA]", protos)
	}
	_ = client.Close()
	<-serverDone
	<-serverDone
}

// fastPathPDU wraps fast-path update records into one fast-path output PDU.
func fastPathPDU(records ...[]byte) []byte {
	var body []byte
	for _, r := range records {
		body = append(body, r...)
	}
	totalLen := 3 + len(body) // header + two-byte length
	out := []byte{0x00, 0x80 | byte(totalLen>>8), byte(totalLen)}
	return append(out, body...)
}

// fastPathRecord builds one unfragmented fast-path update record.
func fastPathRecord(code byte, payload []byte) []byte {
	w := newWireWriter(len(payload) + 3)
	w.u8(code)
	w.u16le(uint16(len(payload)))
	w.bytes(payload)
	return w.data
}

// bitmapRecord builds a fast-path bitmap update that fills one 8x8 tile.
func bitmapRecord(x, y int, r, g, b byte) []byte {
	const n = 8
	rgba := make([]byte, n*n*4)
	for i := 0; i < len(rgba); i += 4 {
		rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = r, g, b, 0xFF
	}
	planar := encodePlanarRGBA(rgba, n, n, true)
	w := newWireWriter(len(planar) + 24)
	w.u16le(0x0001) // UPDATETYPE_BITMAP
	w.u16le(1)
	w.u16le(uint16(x))
	w.u16le(uint16(y))
	w.u16le(uint16(x + n - 1))
	w.u16le(uint16(y + n - 1))
	w.u16le(n)
	w.u16le(n)
	w.u16le(32)
	w.u16le(0x0001 | 0x0400) // BITMAP_COMPRESSION | NO_BITMAP_COMPRESSION_HDR
	w.u16le(uint16(len(planar)))
	w.bytes(planar)
	return fastPathRecord(0x1, w.data)
}

// frameMarkerRecord builds a surface-commands record with one frame marker.
func frameMarkerRecord(begin bool, id uint32) []byte {
	w := newWireWriter(8)
	w.u16le(0x0004) // CMDTYPE_FRAME_MARKER
	if begin {
		w.u16le(0)
	} else {
		w.u16le(1)
	}
	w.u32le(id)
	return fastPathRecord(0x4, w.data)
}

// newActiveTestClient returns a client in the active state on conn, as Dial
// would leave it, with a 32x16 framebuffer.
func newActiveTestClient(conn net.Conn, h Handler) *Client {
	c := &Client{
		log:           slog.New(slog.DiscardHandler),
		handler:       h,
		conn:          conn,
		state:         stateActive,
		fb:            image.NewRGBA(image.Rect(0, 0, 32, 16)),
		channelIDs:    map[string]uint16{},
		pointerCache:  map[int]PointerImage{},
		channelChunks: map[uint16][]byte{},
		kbd:           newRDPKeyboard(),
		userChannel:   1007,
		shareID:       0x000103EA,
	}
	c.srvData.ioChannel = 1003
	c.srvCaps.supportsFrameAcknowledge = true
	return c
}

func (h *testHandler) updateCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updates
}

func waitUpdate(t *testing.T, h *testHandler, what string) {
	t.Helper()
	select {
	case <-h.updated:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for UpdateDone (%s)", what)
	}
}

func startRun(t *testing.T, c *Client, serverConn net.Conn) {
	t.Helper()
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()
	t.Cleanup(func() {
		_ = serverConn.Close()
		select {
		case <-runErr:
		case <-time.After(2 * time.Second):
			t.Errorf("Run did not return after the server closed")
		}
	})
}

func TestBitmapBurstPresentsOneFrame(t *testing.T) {
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	h := newTestHandler()
	c := newActiveTestClient(clientPipe, h)
	startRun(t, c, serverPipe)

	// Six strips of one screen change, sent as separate PDUs back to back.
	var burst []byte
	for i := range 6 {
		burst = append(burst, fastPathPDU(bitmapRecord((i%3)*8, (i/3)*8, 0x10, 0xE0, 0x20))...)
	}
	if _, err := serverPipe.Write(burst); err != nil {
		t.Fatalf("server write: %v", err)
	}
	waitUpdate(t, h, "burst")
	time.Sleep(150 * time.Millisecond)
	if n := h.updateCount(); n != 1 {
		t.Fatalf("UpdateDone calls = %d, want 1 for one burst", n)
	}
	if px := c.Framebuffer().RGBAAt(20, 12); px.G != 0xE0 {
		t.Fatalf("fb pixel(20,12) = %+v, want last strip painted", px)
	}
}

func TestBitmapBurstTailFlushesOverTLS(t *testing.T) {
	cert := makeSelfSignedCert(t)
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()

	tlsSrv := tls.Server(serverPipe, &tls.Config{Certificates: []tls.Certificate{cert}})
	tlsCli := tls.Client(clientPipe, &tls.Config{InsecureSkipVerify: true})
	hsErr := make(chan error, 1)
	go func() { hsErr <- tlsSrv.Handshake() }()
	if err := tlsCli.Handshake(); err != nil {
		t.Fatalf("client TLS handshake: %v", err)
	}
	if err := <-hsErr; err != nil {
		t.Fatalf("server TLS handshake: %v", err)
	}

	h := newTestHandler()
	c := newActiveTestClient(tlsCli, h)
	startRun(t, c, serverPipe)

	// A burst followed by silence must still be presented: the read deadline
	// fires, the client flushes, and reading on the TLS conn goes on.
	start := time.Now()
	if _, err := tlsSrv.Write(append(fastPathPDU(bitmapRecord(0, 0, 0xFF, 0, 0)), fastPathPDU(bitmapRecord(8, 0, 0xFF, 0, 0))...)); err != nil {
		t.Fatalf("server write: %v", err)
	}
	waitUpdate(t, h, "first burst tail")
	if d := time.Since(start); d > time.Second {
		t.Fatalf("tail flush took %v", d)
	}

	time.Sleep(60 * time.Millisecond) // silence well past the flush deadline
	if _, err := tlsSrv.Write(fastPathPDU(bitmapRecord(16, 8, 0, 0, 0xFF))); err != nil {
		t.Fatalf("server write after timeout: %v", err)
	}
	waitUpdate(t, h, "second burst after read timeout")
	if n := h.updateCount(); n != 2 {
		t.Fatalf("UpdateDone calls = %d, want 2", n)
	}
	if px := c.Framebuffer().RGBAAt(20, 12); px.B != 0xFF {
		t.Fatalf("fb pixel(20,12) = %+v, want blue from second burst", px)
	}
}

func TestFrameMarkersFlushAndAcknowledge(t *testing.T) {
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	h := newTestHandler()
	c := newActiveTestClient(clientPipe, h)
	startRun(t, c, serverPipe)

	const frameID = 0x0A0B0C0D
	// The frame begins and paints, then the server pauses mid-frame: a partial
	// frame must not be presented.
	if _, err := serverPipe.Write(fastPathPDU(frameMarkerRecord(true, frameID), bitmapRecord(0, 0, 0, 0xFF, 0))); err != nil {
		t.Fatalf("server write: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if n := h.updateCount(); n != 0 {
		t.Fatalf("UpdateDone calls inside frame = %d, want 0", n)
	}

	ack := make(chan []byte, 1)
	go func() {
		hdr := make([]byte, 4)
		if _, err := readFullConn(serverPipe, hdr); err != nil {
			return
		}
		body := make([]byte, int(hdr[2])<<8|int(hdr[3])-4)
		if _, err := readFullConn(serverPipe, body); err != nil {
			return
		}
		ack <- body
	}()
	if _, err := serverPipe.Write(fastPathPDU(bitmapRecord(8, 0, 0, 0xFF, 0), frameMarkerRecord(false, frameID))); err != nil {
		t.Fatalf("server write: %v", err)
	}
	waitUpdate(t, h, "frame end")
	select {
	case body := <-ack:
		want := binary.LittleEndian.AppendUint32(nil, frameID)
		if !bytes.HasSuffix(body, want) {
			t.Fatalf("frame ack PDU %x does not end with frame id %x", body, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for frame acknowledge")
	}
	if n := h.updateCount(); n != 1 {
		t.Fatalf("UpdateDone calls = %d, want 1 per frame", n)
	}
}

func TestNextPDUFrameCompactsAndRetainsCapacity(t *testing.T) {
	backing := make([]byte, 0, 256)
	buf := backing

	f1 := tpktWrap(bytes.Repeat([]byte{0xAA}, 140)) // 144 bytes > cap/2 (128)
	f2 := tpktWrap(bytes.Repeat([]byte{0xBB}, 40))  // 44 bytes
	buf = append(buf, f1...)
	buf = append(buf, f2[:20]...) // partial f2

	got1, ok, err := nextPDUFrame(&buf)
	if err != nil || !ok {
		t.Fatalf("frame 1: ok=%v err=%v", ok, err)
	}
	if cap(buf) != 256 || len(buf) != 20 {
		t.Fatalf("after compaction: len=%d cap=%d, want len=20 cap=256", len(buf), cap(buf))
	}

	buf = append(buf, f2[20:]...)
	got2, ok, err := nextPDUFrame(&buf)
	if err != nil || !ok {
		t.Fatalf("frame 2: ok=%v err=%v", ok, err)
	}
	if cap(buf) != 256 || len(buf) != 0 {
		t.Fatalf("after drain: len=%d cap=%d, want len=0 cap=256", len(buf), cap(buf))
	}
	// Appending new bytes into buf must not clobber got1.body or got2.body.
	buf = append(buf, bytes.Repeat([]byte{0xCC}, 200)...)
	if !bytes.Equal(got1.body, bytes.Repeat([]byte{0xAA}, 140)) {
		t.Fatalf("got1.body mutated after compaction/reuse")
	}
	if !bytes.Equal(got2.body, bytes.Repeat([]byte{0xBB}, 40)) {
		t.Fatalf("got2.body mutated after drain/reuse")
	}
}

func TestClientInboundAndReadBufReuse(t *testing.T) {
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	go func() { _, _ = io.Copy(io.Discard, serverPipe) }()
	h := newTestHandler()
	c := newActiveTestClient(clientPipe, h)
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	// Send 100 fast-path updates in chunks that leave partial frames across reads.
	pdu := fastPathPDU(bitmapRecord(0, 0, 0x10, 0xE0, 0x20))
	for i := range 100 {
		if _, err := serverPipe.Write(pdu[:len(pdu)/2]); err != nil {
			t.Fatalf("write part1 %d: %v", i, err)
		}
		if _, err := serverPipe.Write(pdu[len(pdu)/2:]); err != nil {
			t.Fatalf("write part2 %d: %v", i, err)
		}
	}
	waitUpdate(t, h, "buffer reuse")
	_ = c.Close()
	if err := <-runErr; err != nil {
		t.Fatalf("Run after Close: %v", err)
	}
	if cap(c.readBuf) != 64*1024 {
		t.Fatalf("readBuf cap = %d, want 65536", cap(c.readBuf))
	}
	if cap(c.inboundBuf) != 128*1024 {
		t.Fatalf("inboundBuf cap = %d, want 131072", cap(c.inboundBuf))
	}
}

func TestAppendInboundCompactionPreservesData(t *testing.T) {
	var c Client
	const framePayloadLen = 40000 - 4
	f1 := tpktWrap(bytes.Repeat([]byte{0x11}, framePayloadLen))
	f2 := tpktWrap(bytes.Repeat([]byte{0x22}, framePayloadLen))
	f3 := tpktWrap(bytes.Repeat([]byte{0x33}, framePayloadLen))
	f4Payload := bytes.Repeat([]byte{0x44}, 14096-4)
	f4 := tpktWrap(f4Payload) // 14096 bytes total: split 10000 + 4096

	initial := make([]byte, 0, len(f1)+len(f2)+len(f3)+10000)
	initial = append(initial, f1...)
	initial = append(initial, f2...)
	initial = append(initial, f3...)
	initial = append(initial, f4[:10000]...) // total = 130000 <= 128*1024 (131072)

	c.appendInbound(initial)
	if cap(c.inboundBuf) != 128*1024 {
		t.Fatalf("initial inboundBuf cap = %d, want 131072", cap(c.inboundBuf))
	}

	// Consume the first two frames (each <= cap/2) so nextPDUFrame advances
	// c.inbound without triggering consumeFrameBytes compaction.
	for i, wantByte := range []byte{0x11, 0x22} {
		got, ok, err := nextPDUFrame(&c.inbound)
		if err != nil || !ok {
			t.Fatalf("frame %d: ok=%v err=%v", i+1, ok, err)
		}
		if len(got.body) != framePayloadLen || got.body[0] != wantByte {
			t.Fatalf("frame %d body mismatch", i+1)
		}
	}

	p := f4[10000:] // 4096 bytes
	if got := cap(c.inbound) - len(c.inbound); got >= len(p) {
		t.Fatalf("precondition failed: remaining tail cap %d >= len(p) %d", got, len(p))
	}
	if len(c.inbound)+len(p) > cap(c.inboundBuf) {
		t.Fatalf("precondition failed: len(c.inbound)+len(p) = %d > cap(c.inboundBuf) = %d", len(c.inbound)+len(p), cap(c.inboundBuf))
	}

	wantInbound := append(bytes.Clone(c.inbound), p...)
	c.appendInbound(p)

	if cap(c.inboundBuf) != 128*1024 {
		t.Fatalf("compaction reallocated inboundBuf to cap=%d", cap(c.inboundBuf))
	}
	if !bytes.Equal(c.inbound, wantInbound) {
		t.Fatalf("compaction lost/corrupted data: len=%d, want len=%d", len(c.inbound), len(wantInbound))
	}

	got3, ok, err := nextPDUFrame(&c.inbound)
	if err != nil || !ok || !bytes.Equal(got3.body, f3[4:]) {
		t.Fatalf("frame 3 after compaction: ok=%v err=%v len=%d", ok, err, len(got3.body))
	}
	got4, ok, err := nextPDUFrame(&c.inbound)
	if err != nil || !ok || !bytes.Equal(got4.body, f4Payload) {
		t.Fatalf("frame 4 after compaction: ok=%v err=%v len=%d", ok, err, len(got4.body))
	}
	if len(c.inbound) != 0 {
		t.Fatalf("remaining inbound len = %d, want 0", len(c.inbound))
	}
}

func TestHandleVirtualChannelConcurrentSetDesktopSize(t *testing.T) {
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	defer serverPipe.Close()
	c := newActiveTestClient(clientPipe, newTestHandler())
	c.srvCaps.virtualChannelChunkSize = 1600
	c.dynvc = newDynamicChannels(1005)

	// Drain client writes from serverPipe so sendChannel never blocks.
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		buf := make([]byte, 4096)
		for {
			if _, err := serverPipe.Read(buf); err != nil {
				return
			}
		}
	}()

	// Open display control channel and deliver caps.
	createDisp := append([]byte{0x10, 0x05}, []byte(displayControlChannelName+"\x00")...)
	caps := newWireWriter(20)
	caps.u8(0x30)
	caps.u8(0x05)
	caps.u32le(0x00000005) // DISPLAYCONTROL_PDU_TYPE_CAPS
	caps.u32le(20)
	caps.u32le(1)
	caps.u32le(3840)
	caps.u32le(2160)
	vc := func(dvc []byte) []byte {
		w := newWireWriter(len(dvc) + 8)
		w.u32le(uint32(len(dvc)))
		w.u32le(0x03)
		w.bytes(dvc)
		return w.data
	}
	if err := c.handleVirtualChannel(1005, vc(createDisp)); err != nil {
		t.Fatalf("createDisp: %v", err)
	}
	if err := c.handleVirtualChannel(1005, vc(caps.data)); err != nil {
		t.Fatalf("caps: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 50 {
			if err := c.SetDesktopSize(1280+i*2, 800+i*2, 100); err != nil {
				t.Errorf("SetDesktopSize: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			if err := c.handleVirtualChannel(1005, vc(caps.data)); err != nil {
				t.Errorf("handleVirtualChannel: %v", err)
				return
			}
		}
	}()
	wg.Wait()
	_ = clientPipe.Close()
	<-drainDone
}

func TestClientCloseUnblocksStalledWrite(t *testing.T) {
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()

	c := newActiveTestClient(clientPipe, newTestHandler())

	// net.Pipe has zero buffering, so writing with nobody reading serverPipe
	// blocks inside conn.Write while holding c.writeMu.
	writeStarted := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		close(writeStarted)
		writeDone <- c.writeRaw([]byte("stalled-packet"))
	}()
	<-writeStarted
	// Give the goroutine a brief moment to enter writeRaw and block in conn.Write.
	time.Sleep(30 * time.Millisecond)

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- c.Close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Client.Close() deadlocked while a stalled writer held writeMu")
	}

	select {
	case err := <-writeDone:
		if err == nil {
			t.Fatal("expected stalled writeRaw to fail after Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled writeRaw did not unblock after Client.Close()")
	}
}
