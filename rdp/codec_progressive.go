// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
)

// RemoteFX Progressive codec ([MS-RDPEGFX] 2.2.4.2, 3.3.8.2) for
// RDPGFX_WIRE_TO_SURFACE_PDU_2.

const gfxCodecCAProgressive uint16 = 0x0009 // RDPGFX_CODECID_CAPROGRESSIVE

// RFX_PROGRESSIVE_DATABLOCK block types ([MS-RDPEGFX] 2.2.4.2.1).
const (
	progBlockSync        uint16 = 0xCCC0
	progBlockFrameBegin  uint16 = 0xCCC1
	progBlockFrameEnd    uint16 = 0xCCC2
	progBlockContext     uint16 = 0xCCC3
	progBlockRegion      uint16 = 0xCCC4
	progBlockTileSimple  uint16 = 0xCCC5
	progBlockTileFirst   uint16 = 0xCCC6
	progBlockTileUpgrade uint16 = 0xCCC7
)

const (
	progTileSide          = 64
	progRegionExtrapolate = 0x01 // RFX_DWT_REDUCE_EXTRAPOLATE
	progTileDifference    = 0x01 // RFX_TILE_DIFFERENCE
	progFullQuality       = 0xFF // progressiveQuality of the final pass
	progMaxQuant          = 7
)

// progWorkers bounds the goroutines that decode the tiles of one region.
var progWorkers = runtime.NumCPU()

// progTile is the client state of one 64x64 tile of a surface: the
// sub-band diffing context (the coefficients DecDwtQ, kept until the surface
// is deleted, [MS-RDPEGFX] 3.3.1.3) and, while the tile is refined, the
// progressive tile context (Sign and BitPos, [MS-RDPEGFX] 3.3.1.2).
type progTile struct {
	coef        [3][4096]int16
	sign        *[3][4096]int8 // nil once the tile reached full quality
	bitPos      [3][rfxBands]uint8
	extrapolate bool // layout of coef
	used        bool
	stamp       uint32 // last region that listed the tile
}

func (t *progTile) full() bool { return t.bitPos == [3][rfxBands]uint8{} }

// progSurface holds the tiles of one surface in a grid of 64x64 cells.
type progSurface struct {
	cols, rows int
	tiles      []*progTile
}

func newProgSurface(width, height int) *progSurface {
	cols, rows := (width+progTileSide-1)/progTileSide, (height+progTileSide-1)/progTileSide
	return &progSurface{cols: cols, rows: rows, tiles: make([]*progTile, cols*rows)}
}

// progTileBlock is a parsed RFX_PROGRESSIVE_TILE_SIMPLE, _FIRST or _UPGRADE block.
type progTileBlock struct {
	kind    uint16
	quant   [3]uint8
	x, y    int
	diff    bool
	quality uint8
	data    [3][]byte // RLGR1 data (SIMPLE, FIRST) or SRL data (UPGRADE) per component
	raw     [3][]byte // raw bits (UPGRADE)
}

// progRegion is a parsed RFX_PROGRESSIVE_REGION.
type progRegion struct {
	extrapolate bool
	quant       [][rfxBands]uint8
	progQuant   [][3][rfxBands]uint8 // BitPos per component and band
	tiles       []progTileBlock
}

// progCodec is the RemoteFX Progressive state of one graphics channel. The
// parse buffers, sign buffers and worker scratch are reused across updates.
type progCodec struct {
	contexts map[uint32]uint16 // Codec Contexts ADM element: context -> surface
	signs    []*[3][4096]int8  // free list
	scratch  []*rfxScratch
	gen      uint32

	regions    []progRegion
	tiles      []progTileBlock
	quants     [][rfxBands]uint8
	progQuants [][3][rfxBands]uint8
	rects      []image.Rectangle
}

func newProgCodec() *progCodec {
	return &progCodec{contexts: map[uint32]uint16{}}
}

func (p *progCodec) getSign() *[3][4096]int8 {
	if n := len(p.signs); n > 0 {
		s := p.signs[n-1]
		p.signs = p.signs[:n-1]
		return s
	}
	return new([3][4096]int8)
}

func (p *progCodec) putSign(s *[3][4096]int8) { p.signs = append(p.signs, s) }

// dropSurface forgets the codec contexts of a deleted surface.
func (p *progCodec) dropSurface(id uint16) {
	for ctx, sid := range p.contexts {
		if sid == id {
			delete(p.contexts, ctx)
		}
	}
}

// deleteEncodingContext processes RDPGFX_DELETE_ENCODING_CONTEXT_PDU
// ([MS-RDPEGFX] 3.3.5.3). The progressive tile contexts of the surface go
// with its last codec context; the coefficients stay for sub-band diffing.
func (g *gfxPipeline) deleteEncodingContext(ctx uint32) {
	p := g.progressive
	if p == nil {
		return
	}
	sid, ok := p.contexts[ctx]
	if !ok {
		return
	}
	delete(p.contexts, ctx)
	for _, other := range p.contexts {
		if other == sid {
			return
		}
	}
	s := g.surfaces[sid]
	if s == nil || s.prog == nil {
		return
	}
	for _, t := range s.prog.tiles {
		if t != nil && t.sign != nil {
			p.putSign(t.sign)
			t.sign = nil
		}
	}
}

// gfxProgressive decodes a RemoteFX Progressive update of WireToSurface2
// into surface s. A malformed update is counted as skipped and leaves the
// surface unchanged.
func (c *Client) gfxProgressive(id uint16, ctx uint32, s *gfxSurface, data []byte) {
	g := c.gfx
	if g.progressive == nil {
		g.progressive = newProgCodec()
	}
	p := g.progressive
	p.contexts[ctx] = id
	if err := p.parse(data, s.width, s.height); err != nil {
		if !errors.Is(err, ErrMalformed) {
			err = fmt.Errorf("%w: %w", ErrMalformed, err)
		}
		c.gfxSkip("malformed RemoteFX Progressive update", "surface", id, "err", err)
		return
	}
	if s.prog == nil {
		s.prog = newProgSurface(s.width, s.height)
	}
	if bad := p.decode(s); bad > 0 {
		// Upgrades without a matching first pass; the other tiles are shown.
		c.gfxSkip("RemoteFX Progressive tiles without progressive state", "surface", id, "tiles", bad)
		return
	}
	c.gfxStats.progressive.Add(1)
}

// parse reads an RFX_PROGRESSIVE_BITMAP_STREAM into p.regions and p.rects,
// checking every field against a width x height surface. Nothing is decoded
// yet, so a malformed stream leaves all state unchanged.
func (p *progCodec) parse(data []byte, width, height int) error {
	p.regions, p.tiles, p.rects = p.regions[:0], p.tiles[:0], p.rects[:0]
	p.quants, p.progQuants = p.quants[:0], p.progQuants[:0]
	cols, rows := (width+progTileSide-1)/progTileSide, (height+progTileSide-1)/progTileSide
	r := newWireReader(data)
	inFrame := false
	for !r.isAtEnd() {
		typ, body, err := progBlock(&r)
		if err != nil {
			return err
		}
		switch typ {
		case progBlockContext:
			if err := body.skip(1, "progressive ctxId"); err != nil {
				return err
			}
			size, err := body.u16le("progressive context tileSize")
			if err != nil {
				return err
			}
			if size != progTileSide {
				return errMalformed("progressive tileSize is not 64")
			}
		case progBlockFrameBegin:
			inFrame = true
		case progBlockFrameEnd:
			inFrame = false
		case progBlockRegion:
			// Regions outside FRAME_BEGIN..FRAME_END are ignored ([MS-RDPEGFX] 2.2.4.2.1.5).
			if inFrame {
				if err := p.parseRegion(&body, cols, rows); err != nil {
					return err
				}
			}
		}
		// SYNC carries only a version; unknown blocks are ignored ([MS-RDPEGFX] 2.2.4.2.1).
	}
	return nil
}

// progBlock reads an RFX_PROGRESSIVE_DATABLOCK header and returns the block data.
func progBlock(r *wireReader) (uint16, wireReader, error) {
	typ, err := r.u16le("progressive blockType")
	if err != nil {
		return 0, wireReader{}, err
	}
	n, err := r.u32le("progressive blockLen")
	if err != nil {
		return 0, wireReader{}, err
	}
	if n < 6 {
		return 0, wireReader{}, errMalformed("progressive blockLen below header size")
	}
	if uint64(n-6) > uint64(r.remaining()) {
		return 0, wireReader{}, errTruncated("progressive blockData")
	}
	body, _ := r.sub(int(n-6), "progressive blockData")
	return typ, body, nil
}

// progQuantVals reads an RFX_COMPONENT_CODEC_QUANT ([MS-RDPEGFX]
// 2.2.4.2.1.5.2): nibbles LL3, HL3, LH3, HH3, HL2, LH2, HH2, HL1, LH1, HH1,
// low nibble first.
func progQuantVals(b []byte) [rfxBands]uint8 {
	var q [rfxBands]uint8
	order := [rfxBands]int{rfxLL3, rfxHL3, rfxLH3, rfxHH3, rfxHL2, rfxLH2, rfxHH2, rfxHL1, rfxLH1, rfxHH1}
	for i, band := range order {
		q[band] = b[i/2] >> (4 * (i % 2)) & 0x0F
	}
	return q
}

func (p *progCodec) parseRegion(r *wireReader, cols, rows int) error {
	h, err := r.bytes(12, "progressive region header")
	if err != nil {
		return err
	}
	hr := newWireReader(h)
	tileSize, _ := hr.u8("")
	numRects, _ := hr.u16le("")
	numQuant, _ := hr.u8("")
	numProgQuant, _ := hr.u8("")
	flags, _ := hr.u8("")
	_, _ = hr.u16le("") // numTiles: the tiles field is parsed by its size
	tileDataSize, _ := hr.u32le("")
	switch {
	case tileSize != progTileSide:
		return errMalformed("progressive region tileSize is not 64")
	case numRects == 0:
		return errMalformed("progressive region without rects")
	case numQuant > progMaxQuant:
		return errMalformed("progressive region numQuant above 7")
	}
	rects, err := r.bytes(int(numRects)*8, "progressive region rects")
	if err != nil {
		return err
	}
	for i := 0; i < len(rects); i += 8 {
		rr := newWireReader(rects[i : i+8])
		x, _ := rr.u16le("")
		y, _ := rr.u16le("")
		w, _ := rr.u16le("")
		h, _ := rr.u16le("")
		p.rects = append(p.rects, image.Rect(int(x), int(y), int(x)+int(w), int(y)+int(h)))
	}
	quant, err := r.bytes(int(numQuant)*5, "progressive region quantVals")
	if err != nil {
		return err
	}
	q0 := len(p.quants)
	for i := 0; i < len(quant); i += 5 {
		p.quants = append(p.quants, progQuantVals(quant[i:i+5]))
	}
	prog, err := r.bytes(int(numProgQuant)*16, "progressive region quantProgVals")
	if err != nil {
		return err
	}
	pq0 := len(p.progQuants)
	for i := 0; i < len(prog); i += 16 {
		// quality (the first byte) is informational.
		p.progQuants = append(p.progQuants, [3][rfxBands]uint8{
			progQuantVals(prog[i+1 : i+6]), progQuantVals(prog[i+6 : i+11]), progQuantVals(prog[i+11 : i+16]),
		})
	}
	if uint64(tileDataSize) > uint64(r.remaining()) {
		return errTruncated("progressive region tiles")
	}
	tr, _ := r.sub(int(tileDataSize), "progressive region tiles")
	t0 := len(p.tiles)
	for !tr.isAtEnd() {
		typ, body, err := progBlock(&tr)
		if err != nil {
			return err
		}
		tb, err := parseProgTile(typ, &body, int(numQuant), int(numProgQuant), cols, rows)
		if err != nil {
			return err
		}
		p.tiles = append(p.tiles, tb)
	}
	p.regions = append(p.regions, progRegion{
		extrapolate: flags&progRegionExtrapolate != 0,
		quant:       p.quants[q0:len(p.quants):len(p.quants)],
		progQuant:   p.progQuants[pq0:len(p.progQuants):len(p.progQuants)],
		tiles:       p.tiles[t0:len(p.tiles):len(p.tiles)],
	})
	return nil
}

// parseProgTile reads the fields after the block header of a tile block
// ([MS-RDPEGFX] 2.2.4.2.1.5.3 to 2.2.4.2.1.5.5).
func parseProgTile(typ uint16, r *wireReader, numQuant, numProgQuant, cols, rows int) (progTileBlock, error) {
	tb := progTileBlock{kind: typ, quality: progFullQuality}
	if typ != progBlockTileSimple && typ != progBlockTileFirst && typ != progBlockTileUpgrade {
		return tb, errMalformed("progressive region holds a non-tile block")
	}
	q, err := r.bytes(3, "progressive tile quantIdx")
	if err != nil {
		return tb, err
	}
	copy(tb.quant[:], q)
	x, err := r.u16le("progressive tile xIdx")
	if err != nil {
		return tb, err
	}
	y, err := r.u16le("progressive tile yIdx")
	if err != nil {
		return tb, err
	}
	tb.x, tb.y = int(x), int(y)
	if typ != progBlockTileUpgrade {
		flags, err := r.u8("progressive tile flags")
		if err != nil {
			return tb, err
		}
		tb.diff = flags&progTileDifference != 0
	}
	if typ != progBlockTileSimple {
		if tb.quality, err = r.u8("progressive tile quality"); err != nil {
			return tb, err
		}
	}
	nLens := 4 // yLen, cbLen, crLen, tailLen
	if typ == progBlockTileUpgrade {
		nLens = 6 // SRL and raw lengths per component
	}
	var lens [6]uint16
	for i := range nLens {
		if lens[i], err = r.u16le("progressive tile data length"); err != nil {
			return tb, err
		}
	}
	for i := range nLens {
		b, err := r.bytes(int(lens[i]), "progressive tile data")
		if err != nil {
			return tb, err
		}
		switch {
		case typ == progBlockTileUpgrade && i%2 == 0:
			tb.data[i/2] = b
		case typ == progBlockTileUpgrade:
			tb.raw[i/2] = b
		case i < 3:
			tb.data[i] = b
		}
		// tailData is ignored ([MS-RDPEGFX] 2.2.4.2.1.5.3).
	}
	for _, qi := range tb.quant {
		if int(qi) >= numQuant {
			return tb, errMalformed("progressive tile quantIdx out of range")
		}
	}
	if tb.quality != progFullQuality && int(tb.quality) >= numProgQuant {
		return tb, errMalformed("progressive tile quality out of range")
	}
	if tb.x >= cols || tb.y >= rows {
		return tb, errMalformed("progressive tile outside the surface")
	}
	return tb, nil
}

// decode applies the parsed regions to surface s in order, decoding the
// tiles of a region in parallel, and returns the number of tiles skipped.
func (p *progCodec) decode(s *gfxSurface) int {
	if len(p.regions) > 0 && len(p.rects) > 0 {
		s.ensurePix()
	}
	ps := s.prog
	bad := 0
	for ri := range p.regions {
		reg := &p.regions[ri]
		p.gen++
		parallel := true
		for i := range reg.tiles {
			tb := &reg.tiles[i]
			idx := tb.y*ps.cols + tb.x
			t := ps.tiles[idx]
			if t == nil {
				t = new(progTile)
				ps.tiles[idx] = t
			}
			if t.stamp == p.gen {
				parallel = false // a tile listed twice is decoded in order
			}
			t.stamp = p.gen
			if tb.kind == progBlockTileFirst && tb.quality != progFullQuality && t.sign == nil {
				t.sign = p.getSign()
			}
		}
		bad += p.decodeRegion(s, reg, parallel)
		for i := range reg.tiles {
			tb := &reg.tiles[i]
			if t := ps.tiles[tb.y*ps.cols+tb.x]; t.sign != nil && t.full() {
				p.putSign(t.sign)
				t.sign = nil
			}
		}
	}
	for _, r := range p.rects {
		s.markDirty(r.Intersect(s.bounds()))
	}
	return bad
}

func (p *progCodec) decodeRegion(s *gfxSurface, reg *progRegion, parallel bool) int {
	n := len(reg.tiles)
	workers := 1
	if parallel {
		workers = max(1, min(progWorkers, n))
	}
	for len(p.scratch) < workers {
		p.scratch = append(p.scratch, new(rfxScratch))
	}
	if workers == 1 {
		bad := 0
		for i := range reg.tiles {
			if !p.decodeTile(p.scratch[0], s, reg, &reg.tiles[i]) {
				bad++
			}
		}
		return bad
	}
	// Tiles are independent and each writes only its own pixels, so the
	// result does not depend on which worker decodes which tile.
	var next, bad atomic.Int32
	var wg sync.WaitGroup
	for w := range workers {
		sc := p.scratch[w]
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if !p.decodeTile(sc, s, reg, &reg.tiles[i]) {
					bad.Add(1)
				}
			}
		})
	}
	wg.Wait()
	return int(bad.Load())
}

// decodeTile runs the entropy decode of one tile block against the tile
// state ([MS-RDPEGFX] 3.3.8.2.1), reconstructs the tile and writes it into s
// clipped to the update's rects. It reports false, leaving the tile
// unchanged, when the block does not fit the tile state.
func (p *progCodec) decodeTile(sc *rfxScratch, s *gfxSurface, reg *progRegion, tb *progTileBlock) bool {
	t := s.prog.tiles[tb.y*s.prog.cols+tb.x]
	l := &rfxLayouts[0]
	if reg.extrapolate {
		l = &rfxLayouts[1]
	}
	var target [3][rfxBands]uint8 // BitPos 0 everywhere: full quality
	if tb.quality != progFullQuality {
		target = reg.progQuant[tb.quality]
	}
	switch tb.kind {
	case progBlockTileSimple, progBlockTileFirst:
		if tb.diff && t.used && t.extrapolate != reg.extrapolate {
			return false
		}
		for c := range 3 {
			var sign []int8
			if tb.kind == progBlockTileFirst && t.sign != nil {
				sign = t.sign[c][:]
			}
			progFirstPass(t.coef[c][:], sign, sc.coef[:], tb.data[c], l.bands[:], target[c][:], tb.diff)
		}
	case progBlockTileUpgrade:
		if t.sign == nil || t.extrapolate != reg.extrapolate {
			return false
		}
		for c := range 3 {
			for b := range rfxBands {
				if target[c][b] > t.bitPos[c][b] {
					return false
				}
			}
		}
		for c := range 3 {
			progUpgradePass(t.coef[c][:], t.sign[c][:], tb.data[c], tb.raw[c], l.bands[:], t.bitPos[c][:], target[c][:])
		}
	}
	t.bitPos, t.extrapolate, t.used = target, reg.extrapolate, true

	for c := range 3 {
		rfxDequantIDWT(sc.plane[c][:], t.coef[c][:], &reg.quant[tb.quant[c]], l, sc)
	}
	rfxYCbCrToRGBA(sc.rgba[:], sc.plane[0][:], sc.plane[1][:], sc.plane[2][:], l.side)
	origin := image.Pt(tb.x*progTileSide, tb.y*progTileSide)
	tile := image.Rectangle{Min: origin, Max: origin.Add(image.Pt(progTileSide, progTileSide))}.Intersect(s.bounds())
	for _, r := range p.rects {
		if r = r.Intersect(tile); !r.Empty() {
			copyPixels(s.pix, s.width, r, sc.rgba[:], progTileSide, r.Min.Sub(origin))
		}
	}
	return true
}

// progFirstPass decodes the RLGR1 data of a first (or only) pass of one
// component ([MS-RDPEGFX] 3.3.8.2.1.1) into coef. bands lists the sub-bands
// in linear order with LL3 last; bitPos gives the progressive quantization
// of each. sign, when not nil, receives the Sign state for later upgrades.
func progFirstPass(coef []int16, sign []int8, buf []int16, data []byte, bands []rfxBand, bitPos []uint8, diff bool) {
	buf = buf[:len(coef)]
	rlgrDecode(data, buf, false)
	ll := bands[len(bands)-1]
	var acc int16
	for i := ll.off; i < ll.off+ll.w*ll.h; i++ {
		acc += buf[i]
		buf[i] = acc
	}
	if !diff {
		clear(coef)
	}
	for b, bd := range bands {
		seg := buf[bd.off : bd.off+bd.w*bd.h]
		dst := coef[bd.off : bd.off+len(seg)]
		shift := bitPos[b]
		for i, v := range seg {
			dst[i] += v << shift
		}
		if sign != nil && b != len(bands)-1 {
			sg := sign[bd.off : bd.off+len(seg)]
			for i, v := range seg {
				sg[i] = progSign(int(v))
			}
		}
	}
}

// progUpgradePass decodes an upgrade pass of one component ([MS-RDPEGFX]
// 3.3.8.2.1.2) from SRL and raw bits, moving each band from prev to target
// BitPos. The caller checks that no band moves up.
func progUpgradePass(coef []int16, sign []int8, srlData, rawData []byte, bands []rfxBand, prev, target []uint8) {
	srl := srlReader{bits: rfxBits{data: srlData}, kp: 8}
	raw := rfxBits{data: rawData}
	last := len(bands) - 1
	for b, bd := range bands {
		nBits := uint(prev[b] - target[b])
		if nBits == 0 {
			continue
		}
		shift := target[b]
		lo, hi := bd.off, bd.off+bd.w*bd.h
		if b == last {
			// LL3 is always sent raw and has no sign state.
			for i := lo; i < hi; i++ {
				coef[i] += int16(raw.bits(nBits)) << shift
			}
			continue
		}
		for i := lo; i < hi; i++ {
			switch {
			case sign[i] > 0:
				coef[i] += int16(raw.bits(nBits)) << shift
			case sign[i] < 0:
				coef[i] -= int16(raw.bits(nBits)) << shift
			default:
				v := srl.next(nBits)
				coef[i] += int16(v) << shift
				sign[i] = progSign(v)
			}
		}
	}
}

func progSign(v int) int8 {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

// srlReader decodes the Simplified Run-Length stream of an upgrade pass
// ([MS-RDPEGFX] 3.1.8.1.5): zero runs coded as in RLGR, nonzero values as a
// sign bit and a unary magnitude. Runs continue across bands.
type srlReader struct {
	bits  rfxBits
	kp    int
	zeros int  // zeros left in the current run
	value bool // a nonzero value follows the run
}

// next returns the next value, whose magnitude has at most nBits bits.
func (s *srlReader) next(nBits uint) int {
	for {
		if s.zeros > 0 {
			s.zeros--
			return 0
		}
		if s.value {
			s.value = false
			neg := s.bits.bit() != 0
			maxMag := 1<<nBits - 1
			mag := 1
			for mag < maxMag && s.bits.bit() == 0 {
				mag++
			}
			if neg {
				return -mag
			}
			return mag
		}
		k := uint(s.kp >> rlgrLSGR)
		if s.bits.bit() == 0 {
			s.zeros = 1 << k
			s.kp = min(s.kp+rlgrUpGR, rlgrKPMax)
		} else {
			s.zeros = int(s.bits.bits(k))
			s.kp = max(s.kp-rlgrDnGR, 0)
			s.value = true
		}
	}
}
