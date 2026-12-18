// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

const testMsgChannel = 1006

// captureConn keeps what the client writes; reads are not used.
type captureConn struct {
	net.Conn
	mu  sync.Mutex
	out bytes.Buffer
}

func (c *captureConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.Write(b)
}

func (c *captureConn) take() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := bytes.Clone(c.out.Bytes())
	c.out.Reset()
	return b
}

// clientSends splits the client's output into its Send Data Requests.
func clientSends(t *testing.T, out []byte) []sentData {
	t.Helper()
	var sent []sentData
	for len(out) > 0 {
		f, ok, err := nextPDUFrame(&out)
		if err != nil || !ok || f.kind != frameTPKT {
			t.Fatalf("client output is not whole TPKTs: %v", err)
		}
		d, err := parseSendDataRequest(f.body)
		if err != nil {
			t.Fatalf("client output: %v", err)
		}
		sent = append(sent, d)
	}
	return sent
}

func newAutoDetectTestClient() (*Client, *captureConn) {
	conn := &captureConn{}
	c := newActiveTestClient(conn, newTestHandler())
	c.msgChannel = testMsgChannel
	return c, conn
}

// msgChannelPDU is the userData of a message channel PDU: a basic security
// header and body.
func msgChannelPDU(flags uint16, body []byte) []byte {
	w := newWireWriter(4 + len(body))
	w.u16le(flags)
	w.u16le(0)
	w.bytes(body)
	return w.data
}

func adRequest(hdrLen uint8, seq, reqType uint16, rest ...byte) []byte {
	w := newWireWriter(6 + len(rest))
	w.u8(hdrLen)
	w.u8(autoDetectRequest)
	w.u16le(seq)
	w.u16le(reqType)
	w.bytes(rest)
	return msgChannelPDU(secAutodetectReq, w.data)
}

// adWithPayload is a Bandwidth Measure Payload or connect-time Stop.
func adWithPayload(seq, reqType uint16, n int) []byte {
	rest := binary.LittleEndian.AppendUint16(nil, uint16(n))
	return adRequest(0x08, seq, reqType, append(rest, bytes.Repeat([]byte{0xA5}, n)...)...)
}

func adNetChar(seq, reqType uint16, vals ...uint32) []byte {
	var rest []byte
	for _, v := range vals {
		rest = binary.LittleEndian.AppendUint32(rest, v)
	}
	return adRequest(uint8(6+len(rest)), seq, reqType, rest...)
}

func heartbeatPDU(period byte) []byte {
	return msgChannelPDU(secHeartbeat, []byte{0, period, 3, 5})
}

// wantAutoDetectResponse checks that the client sent exactly rsp on the
// message channel, behind a basic security header with SEC_AUTODETECT_RSP.
func wantAutoDetectResponse(t *testing.T, sent []sentData, rsp []byte) {
	t.Helper()
	want := msgChannelPDU(secAutodetectRsp, rsp)
	if len(sent) != 1 || sent[0].channel != testMsgChannel || !bytes.Equal(sent[0].payload, want) {
		t.Fatalf("sent %+v, want one PDU on channel %d: %x", sent, testMsgChannel, want)
	}
}

func TestAutoDetectRTTResponse(t *testing.T) {
	c, conn := newAutoDetectTestClient()
	for i, typ := range []uint16{adRTTConnectTime, adRTTContinuous} {
		seq := uint16(0x1234 + i)
		if err := c.handleMessageChannel(adRequest(6, seq, typ), time.Now()); err != nil {
			t.Fatalf("RTT request %#x: %v", typ, err)
		}
		// RDP_RTT_RESPONSE: headerLength 6, TYPE_ID_AUTODETECT_RESPONSE,
		// the request's sequenceNumber, responseType 0.
		wantAutoDetectResponse(t, clientSends(t, conn.take()), []byte{0x06, 0x01, byte(seq), byte(seq >> 8), 0, 0})
	}
	if st := c.AutoDetectStats(); st.RTTResponses != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestAutoDetectConnectTimeBandwidth(t *testing.T) {
	c, conn := newAutoDetectTestClient()
	t0 := time.Unix(1000, 0)
	steps := []struct {
		pdu []byte
		at  time.Duration
	}{
		{adRequest(6, 1, adBWStartConnectTime), 0},
		{adWithPayload(2, adBWPayload, 100), 5 * time.Millisecond},
		{adWithPayload(3, adBWPayload, 100), 10 * time.Millisecond},
		{adWithPayload(4, adBWStopConnectTime, 50), 25*time.Millisecond + 400*time.Microsecond},
	}
	for _, s := range steps {
		if err := c.handleMessageChannel(s.pdu, t0.Add(s.at)); err != nil {
			t.Fatalf("handleMessageChannel: %v", err)
		}
	}
	// byteCount: two Payload messages (8-byte header + 100) and the Stop's
	// (8 + 50); timeDelta 25.4 ms rounds to 25; responseType 0x0003.
	rsp := autoDetectBandwidthResults(4, adRspBWConnectTime, 25, 2*108+58)
	wantAutoDetectResponse(t, clientSends(t, conn.take()), rsp)
	if !bytes.Equal(rsp, []byte{0x0E, 0x01, 4, 0, 0x03, 0, 25, 0, 0, 0, 0x12, 0x01, 0, 0}) {
		t.Fatalf("RDP_BW_RESULTS = %x", rsp)
	}
	if st := c.AutoDetectStats(); st.BandwidthResults != 1 || st.LastTimeDeltaMs != 25 || st.LastByteCount != 274 {
		t.Fatalf("stats %+v", st)
	}
}

// TestAutoDetectContinuousBandwidth feeds whole PDUs through the read path:
// what counts is every PDU after the Start, the Stop included, and the
// times are those of the reads that completed them.
func TestAutoDetectContinuousBandwidth(t *testing.T) {
	c, conn := newAutoDetectTestClient()
	frame := func(payload []byte) []byte { return x224Data(mcsSendDataIndicationPDU(testMsgChannel, payload)) }
	start, hb, stop := frame(adRequest(6, 7, adBWStartContinuous)), frame(heartbeatPDU(5)), frame(adRequest(6, 8, adBWStopContinuous))
	t0 := time.Unix(2000, 0)
	feed := func(at time.Duration, frames ...[]byte) {
		for _, f := range frames {
			c.inbound = append(c.inbound, f...)
		}
		c.lastRead = t0.Add(at)
		for range frames {
			if err := c.readAndDispatchOne(); err != nil {
				t.Fatalf("readAndDispatchOne: %v", err)
			}
		}
	}
	feed(0, start)
	feed(10*time.Millisecond, hb, hb)
	feed(40*time.Millisecond, stop)
	rsp := autoDetectBandwidthResults(8, adRspBWContinuous, 40, uint32(2*len(hb)+len(stop)))
	wantAutoDetectResponse(t, clientSends(t, conn.take()), rsp)
	if st := c.AutoDetectStats(); st.Heartbeats != 2 || st.HeartbeatPeriodS != 5 {
		t.Fatalf("stats %+v", st)
	}

	// A Stop with no Start reports nothing measured; a delta under half a
	// millisecond reads 1 ms.
	if err := c.handleMessageChannel(adRequest(6, 9, adBWStopContinuous), t0); err != nil {
		t.Fatal(err)
	}
	wantAutoDetectResponse(t, clientSends(t, conn.take()), autoDetectBandwidthResults(9, adRspBWContinuous, 0, 0))
	for _, p := range [][]byte{adRequest(6, 10, adBWStartContinuous), adRequest(6, 11, adBWStopContinuous)} {
		c.autoDetect.observe(100)
		if err := c.handleMessageChannel(p, t0); err != nil {
			t.Fatal(err)
		}
	}
	wantAutoDetectResponse(t, clientSends(t, conn.take()), autoDetectBandwidthResults(11, adRspBWContinuous, 1, 100))
}

func TestAutoDetectNetworkCharacteristics(t *testing.T) {
	c, conn := newAutoDetectTestClient()
	cases := []struct {
		pdu  []byte
		want AutoDetectStats
	}{
		{adNetChar(1, adNetCharAll, 3, 250000, 5), AutoDetectStats{NetCharResults: 1, HasBaseRTT: true, BaseRTTMs: 3, HasBandwidth: true, BandwidthKbps: 250000, AverageRTTMs: 5}},
		{adNetChar(2, adNetCharBaseAvg, 2, 4), AutoDetectStats{NetCharResults: 2, HasBaseRTT: true, BaseRTTMs: 2, BandwidthKbps: 250000, AverageRTTMs: 4}},
		{adNetChar(3, adNetCharBwAvg, 90000, 7), AutoDetectStats{NetCharResults: 3, BaseRTTMs: 2, HasBandwidth: true, BandwidthKbps: 90000, AverageRTTMs: 7}},
	}
	for i, tc := range cases {
		if err := c.handleMessageChannel(tc.pdu, time.Now()); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if st := c.AutoDetectStats(); st != tc.want {
			t.Fatalf("case %d: stats %+v, want %+v", i, st, tc.want)
		}
	}
	if out := conn.take(); len(out) != 0 {
		t.Fatalf("Network Characteristics Result answered: %x", out)
	}
}

func TestAutoDetectRobustness(t *testing.T) {
	c, conn := newAutoDetectTestClient()
	ignored := [][]byte{
		adRequest(6, 1, 0x0114),                 // Bandwidth Measure Start over lossy UDP
		adRequest(6, 2, 0x7777),                 // unknown requestType
		msgChannelPDU(0x0002, []byte{1, 2, 3}),  // Initiate Multitransport Request
		adWithPayload(3, adBWPayload, 10),       // payload outside a measurement
		msgChannelPDU(secAutodetectRsp, nil),    // nothing the client handles
		msgChannelPDU(0, []byte{0xFF, 0xFF, 0}), // no flags
	}
	for i, p := range ignored {
		if err := c.handleMessageChannel(p, time.Now()); err != nil {
			t.Fatalf("PDU %d: %v", i, err)
		}
	}
	if out := conn.take(); len(out) != 0 {
		t.Fatalf("ignored PDUs answered: %x", out)
	}
	rtt := adRequest(6, 1, adRTTContinuous)
	bad := map[string][]byte{
		"short security header": {0x00, 0x10, 0x00},
		"truncated request":     rtt[:len(rtt)-1],
		"response type":         msgChannelPDU(secAutodetectReq, []byte{6, autoDetectResponse, 1, 0, 1, 0}),
		"headerLength":          adRequest(5, 1, adRTTContinuous),
		"truncated payload":     adWithPayload(1, adBWPayload, 10)[:14],
		"truncated netchar":     adNetChar(1, adNetCharAll, 1, 2),
		"truncated heartbeat":   heartbeatPDU(1)[:6],
		"encrypted":             msgChannelPDU(secAutodetectReq|secEncrypt, []byte{6, 0, 1, 0, 1, 0}),
	}
	for name, p := range bad {
		err := c.handleMessageChannel(p, time.Now())
		if !errors.Is(err, ErrMalformed) && !errors.Is(err, ErrTruncated) && !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if out := conn.take(); len(out) != 0 {
		t.Fatalf("malformed PDUs answered: %x", out)
	}
}

// clientDataBlockTypes lists the types of the GCC client data blocks.
func clientDataBlockTypes(t *testing.T, blocks []byte) []uint16 {
	t.Helper()
	var types []uint16
	for len(blocks) > 0 {
		if len(blocks) < 4 {
			t.Fatalf("client data block header truncated")
		}
		n := int(binary.LittleEndian.Uint16(blocks[2:]))
		if n < 4 || n > len(blocks) {
			t.Fatalf("client data block length %d", n)
		}
		types = append(types, binary.LittleEndian.Uint16(blocks))
		blocks = blocks[n:]
	}
	return types
}

func TestClientDataMessageChannel(t *testing.T) {
	const (
		versionOffset   = 4
		buildOffset     = 20
		earlyCapsOffset = 144
		connTypeOffset  = 210
		wantCoreVersion = uint32(0x0008000C)
		wantClientBuild = uint32(19041)
	)
	cases := []struct {
		name               string
		msgChannel         bool
		autoDetectConnType bool
		wantConnType       uint8
	}{
		{"no_msg_channel_default", false, false, connectionTypeLAN},
		{"no_msg_channel_opt_in", false, true, connectionTypeLAN},
		{"msg_channel_default_lan", true, false, connectionTypeLAN},
		{"msg_channel_autodetect_conn", true, true, connectionTypeAutoDetect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := clientConfig{
				desktopWidth:       800,
				desktopHeight:      600,
				clientName:         "t",
				autoDetectConnType: tc.autoDetectConnType,
			}
			blocks := clientDataBlocks(cfg, ProtoSSL, nil, tc.msgChannel)
			if ver := binary.LittleEndian.Uint32(blocks[versionOffset:]); ver != wantCoreVersion {
				t.Fatalf("CS_CORE version = %#08x, want %#08x", ver, wantCoreVersion)
			}
			if build := binary.LittleEndian.Uint32(blocks[buildOffset:]); build != wantClientBuild {
				t.Fatalf("CS_CORE clientBuild = %d, want %d", build, wantClientBuild)
			}
			flags := binary.LittleEndian.Uint16(blocks[earlyCapsOffset:])
			types := clientDataBlockTypes(t, blocks)
			hasMsg := types[len(types)-1] == 0xC006
			autoDet := flags&earlyCapSupportNetcharAutoDet != 0 && flags&earlyCapSupportHeartbeatPDU != 0
			if hasMsg != tc.msgChannel || autoDet != tc.msgChannel || flags&earlyCapValidConnectionType == 0 {
				t.Fatalf("blocks %#x, earlyCapabilityFlags %#x", types, flags)
			}
			if tc.msgChannel {
				if tail := blocks[len(blocks)-8:]; !bytes.Equal(tail, []byte{0x06, 0xC0, 8, 0, 0, 0, 0, 0}) {
					t.Fatalf("CS_MCS_MSGCHANNEL = %x", tail)
				}
			}
			if got := blocks[connTypeOffset]; got != tc.wantConnType {
				t.Fatalf("connectionType %#x, want %#x", got, tc.wantConnType)
			}
		})
	}
}

// TestClientAutoDetectSession runs the connection sequence against a fake
// server that supports Extended Client Data: the client asks for the
// message channel, joins it, keeps CONNECTION_TYPE_LAN by default (or
// CONNECTION_TYPE_AUTODETECT when AutoDetectConnType is set), answers
// connect-time auto-detection before licensing, and answers continuous
// auto-detection while Run (with gfxWorker) reads.
func TestClientAutoDetectSession(t *testing.T) {
	for _, autoDetectConnType := range []bool{false, true} {
		name := "default_lan"
		wantConnType := connectionTypeLAN
		if autoDetectConnType {
			name = "autodetect_conn"
			wantConnType = connectionTypeAutoDetect
		}
		t.Run(name, func(t *testing.T) {
			runAutoDetectSessionTest(t, autoDetectConnType, wantConnType)
		})
	}
}

func runAutoDetectSessionTest(t *testing.T, autoDetectConnType bool, wantConnType uint8) {
	cert := makeSelfSignedCert(t)
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	defer serverPipe.Close()

	const (
		ioCh, msgCh, dynCh, userCh = 1003, testMsgChannel, 1005, 1007
		shareID                    = 0x000103EA
	)
	var srv *tls.Conn
	ready := make(chan struct{})
	serverDone := make(chan struct{})
	toClient := func(ch uint16, payload []byte) {
		_, _ = srv.Write(x224Data(mcsSendDataIndicationPDU(ch, payload)))
	}
	fromClient := func(what string) sentData {
		d, err := parseSendDataRequest(readTPKTServer(t, srv))
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
		return d
	}
	expectResponse := func(what string, rsp []byte) {
		d := fromClient(what)
		if want := msgChannelPDU(secAutodetectRsp, rsp); d.channel != msgCh || !bytes.Equal(d.payload, want) {
			t.Errorf("%s: client sent %x on channel %d, want %x on %d", what, d.payload, d.channel, want, msgCh)
		}
	}
	go func() {
		defer close(serverDone)
		_ = readTPKTServer(t, serverPipe)
		// RDP_NEG_RSP with EXTENDED_CLIENT_DATA_SUPPORTED.
		confirm := []byte{14, 0xD0, 0, 0, 0, 0, 0, 0x02, negExtendedClientData, 8, 0, byte(ProtoSSL), 0, 0, 0}
		_, _ = serverPipe.Write(tpktWrap(confirm))
		srv = tls.Server(serverPipe, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err := srv.Handshake(); err != nil {
			t.Errorf("server TLS handshake: %v", err)
			return
		}
		defer srv.Close()

		initial := readTPKTServer(t, srv)
		at := bytes.Index(initial, []byte("Duca"))
		if at < 0 {
			t.Errorf("no client data in MCS Connect Initial")
			return
		}
		per := newPERReader(initial[at+4:])
		n, err := per.length()
		if err != nil {
			t.Errorf("client data length: %v", err)
			return
		}
		blocks := per.rest()[:n]
		if types := clientDataBlockTypes(t, blocks); types[len(types)-1] != 0xC006 {
			t.Errorf("client data blocks %#x: no CS_MCS_MSGCHANNEL", types)
		}
		if ver := binary.LittleEndian.Uint32(blocks[4:]); ver != 0x0008000C {
			t.Errorf("CS_CORE version %#08x, want 0x0008000c", ver)
		}
		if build := binary.LittleEndian.Uint32(blocks[20:]); build != 19041 {
			t.Errorf("CS_CORE clientBuild %d, want 19041", build)
		}
		flags := binary.LittleEndian.Uint16(blocks[144:])
		if flags&earlyCapSupportNetcharAutoDet == 0 || flags&earlyCapSupportHeartbeatPDU == 0 || blocks[210] != wantConnType {
			t.Errorf("earlyCapabilityFlags %#x, connectionType %#x (want %#x)", flags, blocks[210], wantConnType)
		}
		msgBlock := binary.LittleEndian.AppendUint16([]byte{0x04, 0x0C, 6, 0}, msgCh)
		_, _ = srv.Write(x224Data(buildMockMCSConnectResponse(ioCh, []uint16{dynCh}, msgBlock)))

		_ = readTPKTServer(t, srv) // ErectDomain
		_ = readTPKTServer(t, srv) // AttachUser
		attach := append([]byte{(11 << 2) | 0x02, 0x00}, perInteger16(userCh, mcsUserIDBase)...)
		_, _ = srv.Write(x224Data(attach))
		for _, want := range []uint16{userCh, ioCh, msgCh, dynCh} {
			req := readTPKTServer(t, srv)[3:]
			if len(req) != 5 || req[0] != 0x38 || binary.BigEndian.Uint16(req[3:]) != want {
				t.Errorf("channel join %x, want channel %d", req, want)
			}
			jc := newWireWriter(8)
			jc.u8((15 << 2) | 0x02)
			jc.u8(0)
			jc.u16be(userCh - mcsUserIDBase)
			jc.u16be(want)
			jc.u16be(want)
			_, _ = srv.Write(x224Data(jc.data))
		}
		_ = readTPKTServer(t, srv) // Client Info

		// Optional Connect-Time Auto-Detection, before licensing.
		toClient(msgCh, adRequest(6, 1, adRTTConnectTime))
		expectResponse("connect-time RTT", []byte{0x06, 0x01, 1, 0, 0, 0})
		toClient(msgCh, adRequest(6, 2, adBWStartConnectTime))
		time.Sleep(30 * time.Millisecond)
		toClient(msgCh, adWithPayload(3, adBWPayload, 1000))
		toClient(msgCh, adWithPayload(4, adBWStopConnectTime, 500))
		d := fromClient("connect-time bandwidth")
		if r := newWireReader(d.payload); len(d.payload) != 18 || d.channel != msgCh {
			t.Errorf("bandwidth results %x on channel %d", d.payload, d.channel)
		} else {
			_ = r.skip(4, "")
			hdr, _ := r.bytes(6, "")
			delta, _ := r.u32le("")
			count, _ := r.u32le("")
			if !bytes.Equal(hdr, []byte{0x0E, 0x01, 4, 0, 0x03, 0}) || delta < 20 || count != 1008+508 {
				t.Errorf("RDP_BW_RESULTS %x: timeDelta %d, byteCount %d", d.payload[4:], delta, count)
			}
		}
		toClient(msgCh, adNetChar(5, adNetCharAll, 1, 100000, 2))

		lic := newWireWriter(16)
		lic.u16le(0x0080)
		lic.u16le(0)
		lic.u8(0xFF)
		lic.u8(0)
		lic.u16le(8)
		lic.u32le(0x00000007)
		toClient(ioCh, lic.data)
		toClient(ioCh, buildMockDemandActive(shareID, 32, 16))
		for range 5 {
			_ = readTPKTServer(t, srv)
		}
		toClient(ioCh, shareDataPDU(shareDataFontMap, shareID, shareServerChannel, make([]byte, 8)))
		_, _ = srv.Read(make([]byte, 64)) // Synchronize input
		close(ready)

		// Continuous auto-detection while Run (with gfxWorker) reads.
		toClient(msgCh, adRequest(6, 6, adRTTContinuous))
		expectResponse("continuous RTT", []byte{0x06, 0x01, 6, 0, 0, 0})
		toClient(msgCh, adRequest(6, 7, adBWStartContinuous))
		hb := heartbeatPDU(4)
		toClient(msgCh, hb)
		stop := adRequest(6, 8, adBWStopContinuous)
		toClient(msgCh, stop)
		d = fromClient("continuous bandwidth")
		frameLen := func(p []byte) int { return len(x224Data(mcsSendDataIndicationPDU(msgCh, p))) }
		if len(d.payload) != 18 || !bytes.Equal(d.payload[4:10], []byte{0x0E, 0x01, 8, 0, 0x0B, 0}) ||
			binary.LittleEndian.Uint32(d.payload[14:]) != uint32(frameLen(hb)+frameLen(stop)) {
			t.Errorf("continuous RDP_BW_RESULTS %x", d.payload)
		}
		toClient(msgCh, adNetChar(9, adNetCharBwAvg, 250000, 3))
		buf := make([]byte, 256)
		for {
			if _, err := srv.Read(buf); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, "mock-rdp:3389", Options{
		Host: "mock-rdp", DesktopWidth: 32, DesktopHeight: 16,
		AutoDetectConnType: autoDetectConnType,
		DialContext:        func(context.Context, string, string) (net.Conn, error) { return clientPipe, nil },
	}, newTestHandler())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if client.msgChannel != msgCh {
		t.Fatalf("message channel %d, want %d", client.msgChannel, msgCh)
	}
	if st := client.AutoDetectStats(); st.RTTResponses != 1 || st.BandwidthResults != 1 || st.NetCharResults != 1 || st.BandwidthKbps != 100000 {
		t.Fatalf("after the connection sequence: stats %+v", st)
	}
	<-ready
	runErr := make(chan error, 1)
	go func() { runErr <- client.Run() }()
	deadline := time.Now().Add(3 * time.Second)
	for client.AutoDetectStats().NetCharResults < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if st := client.AutoDetectStats(); st.RTTResponses != 2 || st.BandwidthResults != 2 ||
		st.NetCharResults != 2 || st.BandwidthKbps != 250000 || st.AverageRTTMs != 3 ||
		st.Heartbeats != 1 || st.HeartbeatPeriodS != 4 {
		t.Fatalf("while running: stats %+v", st)
	}
	_ = client.Close()
	<-serverDone
	if err := <-runErr; err != nil {
		t.Fatalf("Run after Close: %v", err)
	}
}

func FuzzAutoDetect(f *testing.F) {
	f.Add(adRequest(6, 1, adRTTConnectTime))
	f.Add(adRequest(6, 2, adBWStartConnectTime))
	f.Add(adWithPayload(3, adBWPayload, 16))
	f.Add(adWithPayload(4, adBWStopConnectTime, 8))
	f.Add(adRequest(6, 5, adBWStopContinuous))
	f.Add(adNetChar(6, adNetCharAll, 1, 2, 3))
	f.Add(adNetChar(7, adNetCharBwAvg, 2, 3))
	f.Add(heartbeatPDU(5))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, conn := newAutoDetectTestClient()
		at := time.Unix(0, 0)
		for range 2 { // the second pass sees the state the first left
			_ = c.handleMessageChannel(data, at)
			at = at.Add(time.Millisecond)
		}
		for _, d := range clientSends(t, conn.take()) {
			if d.channel != testMsgChannel || len(d.payload) < 4 || binary.LittleEndian.Uint16(d.payload) != secAutodetectRsp {
				t.Fatalf("unexpected client PDU %x on channel %d", d.payload, d.channel)
			}
		}
	})
}
