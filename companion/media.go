// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Pictures and sound over encrypted UDP.
//
// The host offers a UDP port and fresh keys in MsgMediaOffer, inside TLS. The
// client sends reports there until the host's probe, a datagram of full size,
// comes back in one: then UDP works both ways, and the host moves pictures and
// sound over. Everything else stays on TCP. The host alone chooses the path. It
// says so with MsgMediaSwitch, in the TCP stream after the last picture sent
// there, and goes back to TCP when reports stop.
//
// Every picture has a number, on either path. The client decodes in order, asks
// for lost pieces again, and asks for a keyframe when it cannot go on.
//
// With the first probe a host sends a short train of datagrams at once. The
// slowest part of the way spreads them out, which tells its speed before the
// first picture.
//
// When datagrams get lost on a long way, the host adds parity to each item. The
// pieces are dealt to groups in turn, and a parity datagram is the XOR of one
// group: it stands in for any single lost piece, without the round trip of
// asking. The reports carry the number of datagrams received, from which the
// host knows the loss.
//
// Model: specs/tla/MediaPath.tla. Host: MediaPath.swift.
const (
	mediaMaxDatagram = 1200 // fits a tunnel of the usual size
	mediaHeaderSize  = 12   // session, counter
	mediaTagSize     = 16
	mediaMaxPlain    = mediaMaxDatagram - mediaHeaderSize - mediaTagSize
	mediaPieceHeader = 10
	mediaMaxPiece    = mediaMaxPlain - mediaPieceHeader
	mediaParityHead  = 12 // type, stream, number, group, groups, pieces, size of the last piece
	mediaReportSize  = 26 // without requests
	mediaAskSize     = 9
	mediaMaxAsks     = 100

	mediaOfferSize  = 2 + 4 + 32 + 32
	mediaSwitchSize = 1 + 4 + 4
	mediaMaxHeld    = 64 << 20 // bytes of incomplete items

	mediaTick      = 5 * time.Millisecond
	mediaReorder   = 8 * time.Millisecond   // a gap this old is a loss
	mediaReport    = 50 * time.Millisecond  // between reports on UDP
	mediaKnock     = 200 * time.Millisecond // between reports before the first switch
	mediaKnockLate = 2 * time.Second        // and once UDP has failed for a while
	mediaKnockFor  = 5 * time.Second
	mediaAudioWait = 80 * time.Millisecond // sound held up by a loss goes on without it
	mediaStuck     = 250 * time.Millisecond
	mediaKeyEvery  = 500 * time.Millisecond

	mediaTrainEnd = 150 * time.Millisecond // without another datagram of it
	mediaTrainMin = 8                      // datagrams that make it conclusive
)

// Datagram types: host to client, and the client's report.
const (
	mediaPiece  uint8 = 1 // part of a picture or of sound
	mediaTip    uint8 = 2 // the last items sent completely
	mediaProbe  uint8 = 3
	mediaStatus uint8 = 4 // client to host
	mediaTrain  uint8 = 5 // index, count, padding
	mediaParity uint8 = 6 // the XOR of a group of pieces
)

const (
	streamVideo = 0
	streamAudio = 1
)

// MediaOffer tells the client where to receive pictures and sound over UDP.
type MediaOffer struct {
	Port         uint16
	Session      uint32
	HostToClient [32]byte
	ClientToHost [32]byte
}

// MarshalMediaOffer encodes a MsgMediaOffer payload.
func MarshalMediaOffer(o MediaOffer) []byte {
	b := make([]byte, 0, mediaOfferSize)
	b = binary.BigEndian.AppendUint16(b, o.Port)
	b = binary.BigEndian.AppendUint32(b, o.Session)
	b = append(b, o.HostToClient[:]...)
	return append(b, o.ClientToHost[:]...)
}

// UnmarshalMediaOffer decodes a MsgMediaOffer payload.
func UnmarshalMediaOffer(b []byte) (MediaOffer, error) {
	if len(b) != mediaOfferSize {
		return MediaOffer{}, fmt.Errorf("%w: media offer %d bytes", ErrMalformed, len(b))
	}
	o := MediaOffer{Port: binary.BigEndian.Uint16(b), Session: binary.BigEndian.Uint32(b[2:])}
	copy(o.HostToClient[:], b[6:])
	copy(o.ClientToHost[:], b[38:])
	return o, nil
}

// MediaSwitch says where pictures and sound travel from here on, and the
// numbers that the next ones get.
type MediaSwitch struct {
	UDP                  bool
	NextVideo, NextAudio uint32
}

// MarshalMediaSwitch encodes a MsgMediaSwitch payload.
func MarshalMediaSwitch(s MediaSwitch) []byte {
	b := make([]byte, 1, mediaSwitchSize)
	if s.UDP {
		b[0] = 1
	}
	b = binary.BigEndian.AppendUint32(b, s.NextVideo)
	return binary.BigEndian.AppendUint32(b, s.NextAudio)
}

// UnmarshalMediaSwitch decodes a MsgMediaSwitch payload.
func UnmarshalMediaSwitch(b []byte) (MediaSwitch, error) {
	if len(b) != mediaSwitchSize || b[0] > 1 {
		return MediaSwitch{}, fmt.Errorf("%w: media switch", ErrMalformed)
	}
	return MediaSwitch{b[0] == 1, binary.BigEndian.Uint32(b[1:]), binary.BigEndian.Uint32(b[5:])}, nil
}

// mediaSeal encrypts datagrams of one direction. The counter is the nonce, so
// each direction has its own key.
type mediaSeal struct {
	aead    cipher.AEAD
	session uint32
	counter uint64
}

func newMediaSeal(key [32]byte, session uint32) (*mediaSeal, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &mediaSeal{aead: aead, session: session}, nil
}

func (s *mediaSeal) seal(plain []byte) []byte {
	s.counter++
	b := make([]byte, mediaHeaderSize, mediaHeaderSize+len(plain)+mediaTagSize)
	binary.BigEndian.PutUint32(b, s.session)
	binary.BigEndian.PutUint64(b[4:], s.counter)
	return s.aead.Seal(b, mediaNonce(b), plain, b[:mediaHeaderSize])
}

// open decrypts b in place.
func (s *mediaSeal) open(b []byte) (counter uint64, plain []byte, ok bool) {
	if len(b) < mediaHeaderSize+mediaTagSize || binary.BigEndian.Uint32(b) != s.session {
		return 0, nil, false
	}
	plain, err := s.aead.Open(b[mediaHeaderSize:mediaHeaderSize], mediaNonce(b), b[mediaHeaderSize:], b[:mediaHeaderSize])
	return binary.BigEndian.Uint64(b[4:]), plain, err == nil
}

func mediaNonce(header []byte) []byte {
	n := make([]byte, 12)
	copy(n[4:], header[4:mediaHeaderSize])
	return n
}

// mediaItem is a picture or a piece of sound on its way.
type mediaItem struct {
	pieceAt  time.Time // when the last piece came
	pieces   [][]byte
	have     int
	highest  int // highest piece received
	key      bool
	noticed  time.Time // when a gap was first seen, zero for none
	asked    time.Time // last request for what is missing
	answered bool      // the round trip of that request is known
	// Parity, once some has come: one for each group, and the size of the last piece.
	parity       [][]byte
	groups, last int
}

func (it *mediaItem) complete() bool { return it.pieces != nil && it.have == len(it.pieces) }

type mediaStream struct {
	next    uint32 // number of the next item to deliver
	tip     uint32 // highest number known to be sent
	ended   uint32 // every item up to this one is sent completely
	items   map[uint32]*mediaItem
	blocked time.Time // since when next is missing though sent
}

func (s *mediaStream) forget(before uint32) {
	for n := range s.items {
		if n < before {
			delete(s.items, n)
		}
	}
}

type mediaAsk struct {
	stream       uint8
	number       uint32
	first, count uint16 // count 0 asks for the whole item
}

// mediaReceiver puts items in order. It neither sends nor reads the time, and
// is not thread-safe.
type mediaReceiver struct {
	udp     bool
	needKey bool // only a keyframe can be decoded
	video   mediaStream
	audio   mediaStream
	held    int
	rtt     time.Duration // of a request for a lost piece
	keyAt   time.Time     // last request for a keyframe

	onVideo func(payload []byte)
	onAudio func(payload []byte)
}

func newMediaReceiver(onVideo, onAudio func([]byte)) *mediaReceiver {
	return &mediaReceiver{
		video: mediaStream{next: 1, items: map[uint32]*mediaItem{}},
		audio: mediaStream{next: 1, items: map[uint32]*mediaItem{}},
		rtt:   40 * time.Millisecond, onVideo: onVideo, onAudio: onAudio,
	}
}

func (r *mediaReceiver) stream(id uint8) *mediaStream {
	switch id {
	case streamVideo:
		return &r.video
	case streamAudio:
		return &r.audio
	}
	return nil
}

// switched follows the host to another path. Every TCP picture before the
// message is delivered by now.
func (r *mediaReceiver) switched(m MediaSwitch) {
	if r.udp && !m.UDP {
		r.needKey = true // pictures lost on UDP leave a gap
	}
	r.udp = m.UDP
	for s, next := range map[*mediaStream]uint32{&r.video: m.NextVideo, &r.audio: m.NextAudio} {
		s.next, s.blocked = next, time.Time{}
		s.forget(next)
	}
	r.recount()
}

func (r *mediaReceiver) recount() {
	r.held = 0
	for _, s := range []*mediaStream{&r.video, &r.audio} {
		for _, it := range s.items {
			for _, p := range it.pieces {
				r.held += len(p)
			}
			for _, p := range it.parity {
				r.held += len(p)
			}
		}
	}
}

// acceptTCP reports whether a picture from TCP can be decoded.
func (r *mediaReceiver) acceptTCP(key bool) bool {
	if r.needKey && !key {
		return false
	}
	r.needKey = false
	return true
}

// piece takes a mediaPiece datagram without its type.
func (r *mediaReceiver) piece(now time.Time, b []byte) {
	if len(b) < mediaPieceHeader-1 {
		return
	}
	s := r.stream(b[0])
	number := binary.BigEndian.Uint32(b[1:])
	index, count := int(binary.BigEndian.Uint16(b[5:])), int(binary.BigEndian.Uint16(b[7:]))
	data := b[mediaPieceHeader-1:]
	if s == nil || number < s.next || index >= count || r.held+len(data) > mediaMaxHeld {
		return
	}
	it := s.item(number, count)
	s.tip = max(s.tip, number)
	if number > 0 {
		s.ended = max(s.ended, number-1)
	}
	if len(it.pieces) != count || it.pieces[index] != nil {
		return
	}
	if !it.asked.IsZero() && !it.answered {
		it.answered = true
		r.rtt = min(max((r.rtt*3+now.Sub(it.asked))/4, 5*time.Millisecond), time.Second)
	}
	it.pieceAt = now
	it.highest = max(it.highest, index)
	r.store(b[0], it, index, append([]byte(nil), data...))
	if it.groups > 0 {
		r.repair(b[0], it, index%it.groups)
	}
	if it.complete() {
		r.deliver(now)
	}
}

func (r *mediaReceiver) store(stream uint8, it *mediaItem, index int, data []byte) {
	it.pieces[index] = data
	it.have++
	r.held += len(data)
	if index == 0 && stream == streamVideo && len(data) > 10 {
		it.key = data[10]&VideoFlagKeyframe != 0
	}
}

// item returns the item with room for count pieces.
func (s *mediaStream) item(number uint32, count int) *mediaItem {
	it := s.items[number]
	if it == nil {
		it = &mediaItem{}
		s.items[number] = it
	}
	if it.pieces == nil {
		it.pieces, it.highest = make([][]byte, count), -1
	}
	return it
}

// parity takes a mediaParity datagram without its type.
func (r *mediaReceiver) parity(now time.Time, b []byte) {
	if len(b) < mediaParityHead-1 {
		return
	}
	s := r.stream(b[0])
	number := binary.BigEndian.Uint32(b[1:])
	group, groups := int(b[5]), int(b[6])
	count, last := int(binary.BigEndian.Uint16(b[7:])), int(binary.BigEndian.Uint16(b[9:]))
	data := b[mediaParityHead-1:]
	if s == nil || number < s.next || group >= groups || groups > count || last > len(data) || r.held+len(data) > mediaMaxHeld {
		return
	}
	it := s.item(number, count)
	s.tip = max(s.tip, number)
	if len(it.pieces) != count || it.groups != 0 && it.groups != groups || it.complete() {
		return
	}
	if it.parity == nil {
		it.parity, it.groups, it.last = make([][]byte, groups), groups, last
	}
	if it.parity[group] != nil {
		return
	}
	it.parity[group] = append([]byte(nil), data...)
	it.pieceAt = now
	r.held += len(data)
	r.repair(b[0], it, group)
	if it.complete() {
		r.deliver(now)
	}
}

// repair fills the only gap in a group.
func (r *mediaReceiver) repair(stream uint8, it *mediaItem, group int) {
	p, gap := it.parity[group], -1
	for i := group; i < len(it.pieces); i += it.groups {
		if it.pieces[i] == nil {
			if gap >= 0 {
				return
			}
			gap = i
		}
	}
	if p == nil || gap < 0 {
		return
	}
	data := append([]byte(nil), p...)
	for i := group; i < len(it.pieces); i += it.groups {
		if i != gap {
			subtle.XORBytes(data, data, it.pieces[i]) // the shorter one's length
		}
	}
	if gap == len(it.pieces)-1 {
		data = data[:it.last]
	}
	r.store(stream, it, gap, data)
}

// tips takes a mediaTip datagram without its type.
func (r *mediaReceiver) tips(b []byte) {
	if len(b) < 8 {
		return
	}
	for i, s := range []*mediaStream{&r.video, &r.audio} {
		n := binary.BigEndian.Uint32(b[4*i:])
		s.tip, s.ended = max(s.tip, n), max(s.ended, n)
	}
}

func (r *mediaReceiver) take(s *mediaStream, n uint32) []byte {
	it := s.items[n]
	var b []byte
	for _, p := range it.pieces {
		b = append(b, p...)
	}
	s.next, s.blocked = n+1, time.Time{}
	s.forget(n + 1)
	r.recount()
	return b
}

// firstComplete returns the lowest number, 0 for none, of a complete item that
// ok accepts.
func (s *mediaStream) firstComplete(ok func(*mediaItem) bool) uint32 {
	var best uint32
	for n, it := range s.items {
		if it.complete() && ok(it) && (best == 0 || n < best) {
			best = n
		}
	}
	return best
}

func (r *mediaReceiver) deliver(now time.Time) {
	if !r.udp {
		return
	}
	for {
		n := r.video.next
		if it := r.video.items[n]; it == nil || !it.complete() || r.needKey && !it.key {
			// A keyframe makes the pictures before it needless.
			if n = r.video.firstComplete(func(it *mediaItem) bool { return it.key }); n == 0 {
				break
			}
		}
		r.needKey = false
		r.onVideo(r.take(&r.video, n))
	}
	for {
		n := r.audio.next
		if it := r.audio.items[n]; it == nil || !it.complete() {
			n = r.audio.firstComplete(func(*mediaItem) bool { return true })
			if n == 0 || r.audio.blocked.IsZero() || now.Sub(r.audio.blocked) < mediaAudioWait {
				break
			}
		}
		r.onAudio(r.take(&r.audio, n))
	}
}

// tick looks for losses. It returns what to ask for again, and whether to ask
// for a keyframe.
func (r *mediaReceiver) tick(now time.Time) (asks []mediaAsk, key bool) {
	if !r.udp {
		return nil, r.needKey && r.keyDue(now)
	}
	for id, s := range []*mediaStream{&r.video, &r.audio} {
		if s.next > s.tip {
			s.blocked = time.Time{}
			continue
		}
		if s.blocked.IsZero() {
			s.blocked = now
		}
		for n := s.next; n <= s.tip && len(asks) < mediaMaxAsks; n++ {
			asks = r.missing(now, uint8(id), s, n, asks)
		}
	}
	r.deliver(now)
	stuck := !r.video.blocked.IsZero() && now.Sub(r.video.blocked) >= max(mediaStuck, 4*r.rtt)
	return asks, (r.needKey || stuck) && !r.arriving(now) && r.keyDue(now)
}

// arriving reports whether the picture that ends the wait is on its way. On a
// slow link a keyframe takes seconds, and asking for more would only add to the
// queue in front of it.
func (r *mediaReceiver) arriving(now time.Time) bool {
	for n, it := range r.video.items {
		if (it.key || n == r.video.next && !r.needKey) && now.Sub(it.pieceAt) < max(mediaStuck, 4*r.rtt) {
			return true
		}
	}
	return false
}

func (r *mediaReceiver) keyDue(now time.Time) bool {
	if now.Sub(r.keyAt) < mediaKeyEvery {
		return false
	}
	r.keyAt = now
	return true
}

func (r *mediaReceiver) missing(now time.Time, id uint8, s *mediaStream, n uint32, asks []mediaAsk) []mediaAsk {
	it := s.items[n]
	if it == nil {
		if n > s.ended {
			return asks
		}
		it = &mediaItem{}
		s.items[n] = it
	}
	if it.complete() {
		return asks
	}
	end := it.highest // pieces above it may still be on the way
	if n <= s.ended {
		end = len(it.pieces)
	}
	if it.pieces != nil && it.have >= end && n > s.ended {
		it.noticed = time.Time{}
		return asks
	}
	if it.noticed.IsZero() {
		it.noticed = now
	}
	if now.Sub(it.noticed) < mediaReorder || !it.asked.IsZero() && now.Sub(it.asked) < max(r.rtt*3/2, 2*mediaReorder) {
		return asks
	}
	before := len(asks)
	if it.pieces == nil {
		asks = append(asks, mediaAsk{stream: id, number: n})
	}
	for i := 0; i < end && it.pieces != nil && len(asks) < mediaMaxAsks; i++ {
		if it.pieces[i] != nil {
			continue
		}
		first := i
		for i < end && it.pieces[i] == nil {
			i++
		}
		asks = append(asks, mediaAsk{id, n, uint16(first), uint16(i - first)})
	}
	if len(asks) > before {
		it.asked, it.answered = now, false
	}
	return asks
}

// mediaLink is the client's end of the UDP path.
type mediaLink struct {
	c    *Client
	conn *net.UDPConn
	in   *mediaSeal
	done chan struct{}

	sendMu sync.Mutex
	out    *mediaSeal

	echo              uint64        // last probe; guarded by c.mediaMu
	highest, received atomic.Uint64 // counter of the newest datagram, datagrams received
	lossMu            sync.Mutex
	train             linkTrain // guarded by c.mediaMu
	lossHighest       uint64
	lossReceived      uint64
}

// linkTrain measures the link from datagrams that were sent at once.
type linkTrain struct {
	first, last time.Time
	n, bytes    int // after the first
	ended, told bool
}

func (t *linkTrain) add(now time.Time, plain int, final bool) {
	if t.told {
		return
	}
	if t.first.IsZero() {
		t.first = now
	} else {
		t.n++
		t.bytes += plain + mediaHeaderSize + mediaTagSize + 28 // IPv4 and UDP
	}
	t.last, t.ended = now, final
}

// rate returns the speed in kbit/s once, when the train is over, else 0.
func (t *linkTrain) rate(now time.Time) int {
	if t.told || t.first.IsZero() || !t.ended && now.Sub(t.last) < mediaTrainEnd {
		return 0
	}
	t.told = true
	if t.n < mediaTrainMin {
		return 0
	}
	return int(float64(t.bytes) * 8 / 1000 / max(t.last.Sub(t.first), 100*time.Microsecond).Seconds())
}

// timedReader notes when the parts of a message arrive.
type timedReader struct {
	r     io.Reader
	on    bool
	n     int
	marks []timedMark
}

type timedMark struct {
	n  int // bytes until then
	at time.Time
}

const timedMin = 32 << 10 // bytes; less says nothing

func (t *timedReader) start() { t.n, t.marks = 0, t.marks[:0] }

func (t *timedReader) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if t.on {
		t.n += n
		t.marks = append(t.marks, timedMark{t.n, time.Now()})
	}
	return n, err
}

// rate returns the speed of the last message in kbit/s, 0 if unknown. TCP starts
// slowly and waits a round trip between bursts, so the fastest quarter counts,
// without the first.
func (t *timedReader) rate() int {
	if t.n < timedMin {
		return 0
	}
	best, from, quarter := 0.0, timedMark{}, 1
	for _, m := range t.marks {
		if m.n < quarter*t.n/4 {
			continue
		}
		if quarter > 1 {
			took := max(m.at.Sub(from.at), 100*time.Microsecond)
			best = max(best, float64(m.n-from.n)*8/1000/took.Seconds())
		}
		from = m
		quarter = m.n*4/t.n + 1
	}
	return int(best)
}

// openMedia answers the host's offer. A failure leaves everything on TCP.
func (c *Client) openMedia(o MediaOffer) error {
	remote, ok := c.conn.RemoteAddr().(*net.TCPAddr)
	if !ok || o.Port == 0 {
		return errors.New("companion: no address for UDP")
	}
	in, err := newMediaSeal(o.HostToClient, o.Session)
	if err != nil {
		return err
	}
	out, err := newMediaSeal(o.ClientToHost, o.Session)
	if err != nil {
		return err
	}
	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: remote.IP, Port: int(o.Port), Zone: remote.Zone})
	if err != nil {
		return err
	}
	_ = conn.SetReadBuffer(4 << 20)
	l := &mediaLink{c: c, conn: conn, in: in, out: out, done: make(chan struct{})}
	c.mediaMu.Lock()
	defer c.mediaMu.Unlock()
	if c.media != nil || c.closed.Load() {
		_ = conn.Close()
		return nil
	}
	c.media = l
	c.link.Store(l)
	go l.read()
	go l.run()
	return nil
}

func (l *mediaLink) close() {
	close(l.done)
	_ = l.conn.Close()
}

func (l *mediaLink) read() {
	b := make([]byte, 2048)
	for {
		n, err := l.conn.Read(b)
		if err != nil {
			select {
			case <-l.done:
				return
			case <-time.After(20 * time.Millisecond): // a port that is closed for now
				continue
			}
		}
		if counter, plain, ok := l.in.open(b[:n]); ok && len(plain) > 0 {
			l.handle(time.Now(), counter, plain)
		}
	}
}

func (l *mediaLink) handle(now time.Time, counter uint64, b []byte) {
	c := l.c
	c.mediaMu.Lock()
	defer c.mediaMu.Unlock()
	l.highest.Store(max(l.highest.Load(), counter)) // one writer
	l.received.Add(1)
	before := c.rx.video.next
	switch b[0] {
	case mediaPiece:
		c.rx.piece(now, b[1:])
	case mediaParity:
		c.rx.parity(now, b[1:])
	case mediaTip:
		c.rx.tips(b[1:])
	case mediaProbe:
		if len(b) >= 9 {
			l.echo = binary.BigEndian.Uint64(b[1:])
			l.report(nil)
		}
	case mediaTrain:
		if len(b) >= 3 {
			l.train.add(now, len(b), b[1]+1 == b[2])
		}
	}
	if c.rx.video.next != before {
		l.report(nil) // opens the host's send gate
	}
}

// report tells the host what arrived. c.mediaMu is held.
func (l *mediaLink) report(asks []mediaAsk) {
	b := make([]byte, 0, mediaReportSize+len(asks)*mediaAskSize)
	b = append(b, mediaStatus)
	b = binary.BigEndian.AppendUint64(b, l.echo)
	b = binary.BigEndian.AppendUint64(b, l.highest.Load())
	b = binary.BigEndian.AppendUint32(b, l.c.rx.video.next-1)
	b = binary.BigEndian.AppendUint32(b, l.c.rx.audio.next-1)
	b = append(b, uint8(len(asks)))
	for _, a := range asks {
		b = append(b, a.stream)
		b = binary.BigEndian.AppendUint32(b, a.number)
		b = binary.BigEndian.AppendUint16(b, a.first)
		b = binary.BigEndian.AppendUint16(b, a.count)
	}
	b = binary.BigEndian.AppendUint64(b, l.received.Load()) // hosts before parity ignore it
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	_, _ = l.conn.Write(l.out.seal(b))
}

func (l *mediaLink) run() {
	t := time.NewTicker(mediaTick)
	defer t.Stop()
	start, last := time.Now(), time.Time{}
	for {
		select {
		case <-l.done:
			return
		case <-t.C:
		}
		now := time.Now()
		c := l.c
		c.mediaMu.Lock()
		asks, key := c.rx.tick(now)
		if kbps := l.train.rate(now); kbps > 0 {
			c.log.Info("companion: link measured", "kbps", kbps)
			if c.onRate != nil {
				c.onRate(kbps)
			}
		}
		every := mediaReport
		if !c.rx.udp {
			every = mediaKnock
			if now.Sub(start) > mediaKnockFor {
				every = mediaKnockLate
			}
		}
		if len(asks) > 0 || now.Sub(last) >= every {
			last = now
			l.report(asks)
		}
		c.mediaMu.Unlock()
		if key {
			_ = c.RequestKeyframe()
		}
	}
}

// MediaUDP reports whether pictures and sound travel over UDP now. A Handler
// may call it.
func (c *Client) MediaUDP() bool { return c.onUDP.Load() }

// MediaLoss returns the datagrams lost since the last call, per mille; 0 on TCP.
// A Handler may call it.
func (c *Client) MediaLoss() int {
	l := c.link.Load()
	if l == nil || !c.onUDP.Load() {
		return 0
	}
	l.lossMu.Lock()
	defer l.lossMu.Unlock()
	highest, received := l.highest.Load(), l.received.Load()
	sent, got := highest-l.lossHighest, received-l.lossReceived
	if sent < 50 {
		return 0 // too few to tell
	}
	l.lossHighest, l.lossReceived = highest, received
	if got >= sent {
		return 0
	}
	return int((sent - got) * 1000 / sent)
}
