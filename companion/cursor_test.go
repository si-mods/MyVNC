// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"bytes"
	"errors"
	"testing"
)

func TestCursorShapeWire(t *testing.T) {
	if CapCursorShape != 1<<14 || MsgCursorShape != 0x24 {
		t.Fatalf("cap %#x, message %#x", CapCursorShape, MsgCursorShape)
	}
	c := CursorShape{Width: 2, Height: 1, HotX: 1, HotY: 0, Pix: []byte{1, 2, 3, 4, 5, 6, 7, 8}}
	b, err := MarshalCursorShape(c)
	if err != nil {
		t.Fatal(err)
	}
	// The same vector is in MyVNCHostTests.swift.
	if want := []byte{0, 2, 0, 1, 0, 1, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}; !bytes.Equal(b, want) {
		t.Fatalf("payload %x, want %x", b, want)
	}
	got, err := UnmarshalCursorShape(b)
	if err != nil || got.Width != 2 || got.Height != 1 || got.HotX != 1 || got.HotY != 0 || !bytes.Equal(got.Pix, c.Pix) {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	for name, bad := range map[string][]byte{
		"short":          b[:7],
		"missing pixels": b[:15],
		"extra pixels":   append(bytes.Clone(b), 0),
		"empty":          {0, 0, 0, 0, 0, 0, 0, 0},
		"too wide":       append([]byte{1, 1, 0, 1, 0, 0, 0, 0}, make([]byte, 257*4)...),
		"hotspot":        {0, 1, 0, 1, 0, 1, 0, 0, 1, 2, 3, 4},
	} {
		if _, err := UnmarshalCursorShape(bad); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v, want ErrMalformed", name, err)
		}
	}
}
