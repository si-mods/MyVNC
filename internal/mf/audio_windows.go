// SPDX-License-Identifier: GPL-2.0-or-later
//
// The Windows AAC decoder MFT (CMSAACDecMFT), through the same COM
// vtables the video decoders use. Input is one AAC access unit (raw
// AAC frame, no ADTS) with its AudioSpecificConfig as MF_MT_USER_DATA;
// output is PCM 16-bit interleaved at the config's rate and channels.

//go:build windows

package mf

import (
	"errors"
	"fmt"
	"unsafe"
)

// ErrNoAudioDecoder means no AAC decoder MFT is here (a Windows N edition
// without the Media Feature Pack, say), or it took no such input.
var ErrNoAudioDecoder = errors.New("mf: no Media Foundation AAC decoder")

var (
	mftCategoryAudioDecoder = guid{0x9ea73fb4, 0xef7a, 0x4559, [8]byte{0x8d, 0x5d, 0x71, 0x9d, 0x8f, 0x04, 0x26, 0xc7}}
	mfMediaTypeAudio        = fourCC("auds")
	subtypeAAC              = waveFormat(0x1610) // MFAudioFormat_AAC
	subtypePCM              = waveFormat(1)      // MFAudioFormat_PCM
)

// waveFormat is the subtype of a WAVE_FORMAT tag.
func waveFormat(tag uint32) guid {
	return guid{tag, 0, 0x10, [8]byte{0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}}
}

// Media type attributes the audio path needs beyond the shared ones.
var (
	mfMTAudioSamplesPerSecond = guid{0x5faeeae7, 0x0290, 0x4c31, [8]byte{0x9e, 0x8a, 0xc5, 0x34, 0xf6, 0x8d, 0x9d, 0xba}}
	mfMTAudioNumChannels      = guid{0x37e48bf5, 0x645e, 0x4c5b, [8]byte{0x89, 0xde, 0xad, 0xa9, 0xe2, 0x9b, 0x69, 0x6a}}
	mfMTAudioBitsPerSample    = guid{0xf2deb57f, 0x40fa, 0x4764, [8]byte{0xaa, 0x33, 0xed, 0x4f, 0x2d, 0x1f, 0xf6, 0x69}}
	mfMTUserData              = guid{0xb6bc765f, 0x4c3b, 0x40a4, [8]byte{0xbd, 0x51, 0x25, 0x35, 0xb6, 0x6f, 0xe0, 0x9d}}
	mfMTAACPayloadType        = guid{0xbfbabe79, 0x7434, 0x4d1c, [8]byte{0x94, 0xf0, 0x72, 0xa3, 0xb9, 0xe1, 0x71, 0x88}}
)

const (
	aacPayloadRaw  = 0 // raw AAC frames, what the Mac's stream carries
	mftNotifyBegin = 0x10000000
	mftNotifyDrain = 0x10000002
	mftNotifyType  = 0x10000003
)

// audioMFT is one AAC decoder MFT.
type audioMFT struct {
	mft     uintptr
	rate    int
	chans   int
	outSize uint32
}

// NewAudioDecoder opens the AAC decoder MFT for a stream whose
// AudioSpecificConfig is asc, expecting rate and channels out. It fails
// with ErrNoAudioDecoder when there is no AAC decoder MFT here.
func NewAudioDecoder(asc []byte, rate, chans int) (*AudioDecoder, error) {
	a, err := openAudioMFT(asc, rate, chans)
	if err != nil {
		return nil, err
	}
	return &AudioDecoder{a}, nil
}

// AudioDecoder decodes AAC access units into PCM16 interleaved samples.
type AudioDecoder struct {
	a *audioMFT
}

// Decode decodes one access unit. No PCM yet — the decoder buffers a
// frame or two — is not an error: it returns nil.
func (d *AudioDecoder) Decode(au []byte) ([]byte, error) { return d.a.Decode(au) }

// Flush returns the PCM the decoder still holds, as at the stream's end.
func (d *AudioDecoder) Flush() ([]byte, error) { return d.a.Flush() }

// Close releases the MFT.
func (d *AudioDecoder) Close() { d.a.close() }

// openAudioMFT activates CMSAACDecMFT and sets the stream's input type
// from an AudioSpecificConfig, as the Mac's offer carries it in its
// audio blob: 2 bytes, frequency index and channel config of an
// AAC-ELD+SBR stream.
func openAudioMFT(asc []byte, rate, chans int) (*audioMFT, error) {
	if err := initThread(); err != nil {
		return nil, err
	}
	list, err := enumMFT(mftCategoryAudioDecoder, mfMediaTypeAudio, subtypeAAC)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoAudioDecoder, err)
	}
	defer releaseAll(list)
	a := &audioMFT{rate: rate, chans: chans}
	for _, act := range list {
		var m uintptr
		if failed(comCall(act, activateActivate, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&m)))) {
			continue
		}
		a.mft = m
		if err := a.configure(asc, rate, chans); err == nil {
			return a, nil
		}
		release(m)
		a.mft = 0
	}
	return nil, ErrNoAudioDecoder
}

func (a *audioMFT) close() {
	release(a.mft)
	a.mft = 0
}

// configure sets the input type (AAC with the codec's private data) and
// takes the PCM output type the MFT offers.
func (a *audioMFT) configure(asc []byte, rate, chans int) error {
	var t uintptr
	if hr, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&t))); failed(hr) {
		return hrError("MFCreateMediaType", hr)
	}
	comCall(t, attrSetGUID, uintptr(unsafe.Pointer(&mfMTMajorType)), uintptr(unsafe.Pointer(&mfMediaTypeAudio)))
	comCall(t, attrSetGUID, uintptr(unsafe.Pointer(&mfMTSubtype)), uintptr(unsafe.Pointer(&subtypeAAC)))
	comCall(t, attrSetUINT32, uintptr(unsafe.Pointer(&mfMTAudioSamplesPerSecond)), uintptr(rate))
	comCall(t, attrSetUINT32, uintptr(unsafe.Pointer(&mfMTAudioNumChannels)), uintptr(chans))
	comCall(t, attrSetUINT32, uintptr(unsafe.Pointer(&mfMTAudioBitsPerSample)), 16)
	comCall(t, attrSetUINT32, uintptr(unsafe.Pointer(&mfMTAACPayloadType)), aacPayloadRaw)
	if len(asc) > 0 {
		comCall(t, attrSetBlob, uintptr(unsafe.Pointer(&mfMTUserData)),
			uintptr(unsafe.Pointer(&asc[0])), uintptr(len(asc)))
	}
	hr := comCall(a.mft, mftSetInputType, 0, t, 0)
	release(t)
	if failed(hr) {
		return hrError("audio SetInputType", hr)
	}
	if err := a.setOutput(); err != nil {
		return err
	}
	comCall(a.mft, mftProcessMessage, mftNotifyBegin, 0)
	comCall(a.mft, mftProcessMessage, mftNotifyType, 0)
	return nil
}

// setOutput takes the first offered PCM output type.
func (a *audioMFT) setOutput() error {
	var chosen uintptr
	for i := 0; ; i++ {
		var t uintptr
		hr := comCall(a.mft, mftGetOutputAvailable, 0, uintptr(i), uintptr(unsafe.Pointer(&t)))
		if failed(hr) {
			break
		}
		var sub guid
		comCall(t, attrGetGUID, uintptr(unsafe.Pointer(&mfMTSubtype)), uintptr(unsafe.Pointer(&sub)))
		if chosen == 0 && sub == subtypePCM {
			chosen = t
			continue
		}
		release(t)
	}
	if chosen == 0 {
		return fmt.Errorf("mf: the AAC MFT offers no PCM output")
	}
	hr := comCall(a.mft, mftSetOutputType, 0, chosen, 0)
	release(chosen)
	if failed(hr) {
		return hrError("audio SetOutputType", hr)
	}
	if hr := comCall(a.mft, mftGetOutputCurrent, 0, uintptr(unsafe.Pointer(&chosen))); failed(hr) {
		return hrError("audio GetOutputCurrentType", hr)
	}
	defer release(chosen)
	var rate, chans uint32
	if !failed(comCall(chosen, attrGetUINT32, uintptr(unsafe.Pointer(&mfMTAudioSamplesPerSecond)), uintptr(unsafe.Pointer(&rate)))) && rate != 0 {
		a.rate = int(rate)
	}
	if !failed(comCall(chosen, attrGetUINT32, uintptr(unsafe.Pointer(&mfMTAudioNumChannels)), uintptr(unsafe.Pointer(&chans)))) && chans != 0 {
		a.chans = int(chans)
	}
	var si [3]uint32 // MFT_OUTPUT_STREAM_INFO
	comCall(a.mft, mftGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&si)))
	a.outSize = si[1]
	return nil
}

// Decode decodes one access unit into PCM16 interleaved samples (left,
// right, left…). No output yet — AAC decoders buffer a frame or two —
// is not an error: it returns nil.
func (a *audioMFT) Decode(au []byte) ([]byte, error) {
	if a.mft == 0 {
		return nil, errClosed
	}
	if len(au) == 0 {
		return nil, nil
	}
	sample, err := newInputSample(au)
	if err != nil {
		return nil, err
	}
	defer release(sample)
	hr := comCall(a.mft, mftProcessInput, 0, sample, 0)
	if failed(hr) && uint32(hr) != mfENotAccepting {
		return nil, hrError("audio ProcessInput", hr)
	}
	if uint32(hr) == mfENotAccepting {
		// The decoder is a frame behind: pull its output, drop the input.
		out, err := a.drain()
		if err != nil {
			return nil, err
		}
		_ = out
		return nil, nil
	}
	return a.drain()
}

// drain takes the PCM the MFT has now.
func (a *audioMFT) drain() ([]byte, error) {
	var pcm []byte
	for {
		b, err := a.output()
		if err != nil || b == nil {
			return pcm, err
		}
		pcm = append(pcm, b...)
	}
}

// newOutputSample is an empty sample with room for size bytes.
func newOutputSample(size uint32) (uintptr, error) {
	var buf, sample uintptr
	if hr, _, _ := procMFCreateMemBuffer.Call(uintptr(size), uintptr(unsafe.Pointer(&buf))); failed(hr) {
		return 0, hrError("MFCreateMemoryBuffer", hr)
	}
	defer release(buf)
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); failed(hr) {
		return 0, hrError("MFCreateSample", hr)
	}
	comCall(sample, sampleAddBuffer, buf)
	return sample, nil
}

// output takes one buffer of PCM, nil when there is none.
func (a *audioMFT) output() ([]byte, error) {
	// The decoder writes into a sample of ours.
	out, err := newOutputSample(max(a.outSize, 1))
	if err != nil {
		return nil, err
	}
	defer release(out)
	ob := outputDataBuffer{sample: out}
	var status uint32
	hr := comCall(a.mft, mftProcessOutput, 0, 1, uintptr(unsafe.Pointer(&ob)), uintptr(unsafe.Pointer(&status)))
	release(ob.events)
	if uint32(hr) == mfENeedMoreInput {
		return nil, nil
	}
	if failed(hr) {
		return nil, hrError("audio ProcessOutput", hr)
	}
	var buf uintptr
	if hr := comCall(ob.sample, sampleToContig, uintptr(unsafe.Pointer(&buf))); failed(hr) {
		return nil, hrError("audio ConvertToContiguousBuffer", hr)
	}
	defer release(buf)
	var maxLen, cur uint32
	var p uintptr
	if hr := comCall(buf, bufLock, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&cur))); failed(hr) {
		return nil, hrError("audio Lock", hr)
	}
	defer comCall(buf, bufUnlock)
	return append([]byte(nil), unsafe.Slice((*byte)(native(p)), cur)...), nil
}

// Flush drains what the decoder still holds, as when the stream ends.
func (a *audioMFT) Flush() ([]byte, error) {
	comCall(a.mft, mftProcessMessage, mftNotifyDrain, 0)
	return a.drain()
}
