// SPDX-License-Identifier: GPL-2.0-or-later

package mf

// The DXVA profile a stream needs, from its sequence parameter set.

// baseProfile is what a stream of c most likely needs, before its SPS.
func baseProfile(c Codec) string {
	switch c {
	case HEVC:
		return ProfileHEVCMain
	case AV1:
		return ProfileAV1
	}
	return ProfileH264
}

// scan reads the Annex B unit au up to its first slice: the profile its
// SPS needs, empty without one, and whether it holds a picture.
func scan(c Codec, au []byte) (profile string, picture bool) {
	if c == AV1 {
		// AV1 samples are OBUs, not Annex B. The decoder does not use a
		// DXVA profile; any non-empty sample is a picture.
		return "", len(au) > 0
	}
	for i := 0; i+3 < len(au); i++ {
		if au[i] != 0 || au[i+1] != 0 || au[i+2] != 1 {
			continue
		}
		nal := au[i+3:]
		if c == HEVC {
			switch t := nal[0] >> 1 & 0x3f; {
			case t == 33 && profile == "":
				profile = hevcProfile(nal)
			case t < 32:
				return profile, true
			}
		} else {
			switch nal[0] & 0x1f {
			case 7:
				if profile == "" {
					profile = h264Profile(nal)
				}
			case 1, 5:
				return profile, true
			}
		}
	}
	return profile, false
}

// bits reads an RBSP, emulation prevention bytes dropped, past its end
// as zeros.
type bits struct {
	b   []byte
	pos int // bit
}

func newBits(nal []byte) *bits {
	rbsp := make([]byte, 0, len(nal))
	zeros := 0
	for _, c := range nal {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		rbsp = append(rbsp, c)
	}
	return &bits{b: rbsp}
}

func (r *bits) u(n int) uint32 {
	var v uint32
	for range n {
		var bit uint32
		if r.pos>>3 < len(r.b) {
			bit = uint32(r.b[r.pos>>3]>>(7-r.pos&7)) & 1
		}
		v = v<<1 | bit
		r.pos++
	}
	return v
}

func (r *bits) ue() uint32 {
	n := 0
	for r.u(1) == 0 && n < 32 {
		n++
	}
	return 1<<n - 1 + r.u(n)
}

func hevcProfile(nal []byte) string {
	p, _ := hevcSPS(nal)
	return p
}

// nextStartCode returns the index in au at or after from where the next
// Annex B 00 00 01 or 00 00 00 01 start code begins, or len(au) if none.
func nextStartCode(au []byte, from int) int {
	for j := from; j+2 < len(au); j++ {
		if au[j] == 0 && au[j+1] == 0 && au[j+2] == 1 {
			if j > from && au[j-1] == 0 {
				return j - 1
			}
			return j
		}
	}
	return len(au)
}

// isHEVC444 reports whether au contains an HEVC SPS with chroma_format_idc == 3.
func isHEVC444(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] != 0 || au[i+1] != 0 || au[i+2] != 1 {
			continue
		}
		s := i + 3
		switch t := (au[s] >> 1) & 0x3f; {
		case t == 33:
			end := nextStartCode(au, s)
			if _, chroma := hevcSPS(au[s:end]); chroma == 3 {
				return true
			}
			i = end - 1
		case t < 32:
			return false
		}
	}
	return false
}

func hevcSPS(nal []byte) (profile string, chroma uint32) {
	r := newBits(nal)
	r.u(16 + 4) // NAL header, sps_video_parameter_set_id
	subLayers := int(r.u(3))
	r.u(1)
	r.u(2 + 1) // general_profile_space, general_tier_flag
	profileIDC := r.u(5)
	r.u(32 + 48 + 8) // compatibility, constraints, level
	var prof, level [8]bool
	for i := range subLayers {
		prof[i], level[i] = r.u(1) == 1, r.u(1) == 1
	}
	if subLayers > 0 {
		r.u(2 * (8 - subLayers))
	}
	for i := range subLayers {
		if prof[i] {
			r.u(88)
		}
		if level[i] {
			r.u(8)
		}
	}
	r.ue() // sps_seq_parameter_set_id
	chroma = r.ue()
	if chroma == 3 {
		r.u(1)
	}
	r.ue()
	r.ue() // pic size
	if r.u(1) == 1 {
		r.ue()
		r.ue()
		r.ue()
		r.ue() // conformance window
	}
	depth := 8 + r.ue()
	if profileIDC == 9 || profileIDC == 10 {
		return ProfileHEVCSCC, chroma
	}
	switch {
	case chroma == 1 && depth == 8:
		return ProfileHEVCMain, chroma
	case chroma == 1 && depth == 10:
		return ProfileHEVCMain10, chroma
	case chroma == 3 && depth == 8:
		return ProfileHEVCMain444, chroma
	case chroma == 3 && depth == 10:
		return ProfileHEVCMain10444, chroma
	}
	return "HEVC", chroma
}

func (r *bits) se() int32 {
	v := r.ue()
	if v&1 == 1 {
		return int32(v/2 + 1)
	}
	return -int32(v / 2)
}

// h264FullRange reads an H.264 SPS's video_full_range_flag, false when its
// VUI does not give one (the default, video range).
func h264FullRange(nal []byte) bool {
	r := newBits(nal)
	r.u(8) // NAL header
	idc := r.u(8)
	r.u(16) // constraint flags, level_idc
	r.ue()  // seq_parameter_set_id
	switch idc {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma := r.ue()
		if chroma == 3 {
			r.u(1)
		}
		r.ue()
		r.ue()           // bit depths
		r.u(1)           // qpprime_y_zero_transform_bypass_flag
		if r.u(1) == 1 { // seq_scaling_matrix_present_flag
			lists := 8
			if chroma == 3 {
				lists = 12
			}
			for i := range lists {
				if r.u(1) == 0 {
					continue
				}
				size := 16
				if i >= 6 {
					size = 64
				}
				last, next := int32(8), int32(8)
				for range size {
					if next != 0 {
						next = (last + r.se() + 256) % 256
					}
					if next != 0 {
						last = next
					}
				}
			}
		}
	}
	r.ue()          // log2_max_frame_num_minus4
	switch r.ue() { // pic_order_cnt_type
	case 0:
		r.ue()
	case 1:
		r.u(1)
		r.se()
		r.se()
		for n := r.ue(); n > 0 && n < 256; n-- {
			r.se()
		}
	}
	r.ue()
	r.u(1) // max_num_ref_frames, gaps_in_frame_num_value_allowed_flag
	r.ue()
	r.ue()           // picture size in macroblocks
	if r.u(1) == 0 { // frame_mbs_only_flag
		r.u(1)
	}
	r.u(1) // direct_8x8_inference_flag
	if r.u(1) == 1 {
		r.ue()
		r.ue()
		r.ue()
		r.ue() // frame cropping
	}
	if r.u(1) == 0 { // vui_parameters_present_flag
		return false
	}
	if r.u(1) == 1 && r.u(8) == 255 { // aspect_ratio_info, Extended_SAR
		r.u(32)
	}
	if r.u(1) == 1 { // overscan_info_present_flag
		r.u(1)
	}
	if r.u(1) == 0 { // video_signal_type_present_flag
		return false
	}
	r.u(3) // video_format
	return r.u(1) == 1
}

func h264Profile(nal []byte) string {
	r := newBits(nal)
	r.u(8) // NAL header
	idc := r.u(8)
	r.u(16)
	r.ue()
	switch idc {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma := r.ue()
		if chroma == 3 {
			r.u(1)
		}
		if chroma != 1 || r.ue() != 0 {
			return ProfileH264Ext
		}
	}
	return ProfileH264
}
