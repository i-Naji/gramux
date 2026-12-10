// Package mediatest makes the smallest files that internal/media reads, for
// tests.
package mediatest

import (
	"bytes"
	"encoding/binary"
	"time"

	"github.com/i-Naji/gramux/internal/media"
)

const preSkip = 312

// Voice is an OGG file of Opus sound that plays for length, without sound.
func Voice(length time.Duration) []byte {
	page := func(position uint64, body []byte) []byte {
		p := append([]byte("OggS\x00\x00"), binary.LittleEndian.AppendUint64(nil, position)...)
		p = append(p, make([]byte, 12)...) // serial, number, checksum
		p = append(p, 1, byte(len(body)))
		return append(p, body...)
	}
	head := append([]byte("OpusHead\x01\x01"), preSkip&0xff, preSkip>>8)
	head = append(head, 0x80, 0xbb, 0, 0, 0, 0, 0)
	out := page(0, head)
	out = append(out, page(0, []byte("OpusTags"))...)
	return append(out, page(uint64(length*48000/time.Second)+preSkip, bytes.Repeat([]byte{1}, 40))...)
}

func box(kind string, body ...[]byte) []byte {
	all := bytes.Join(body, nil)
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(all)+8)), kind...), all...)
}

// Video is an MP4 file with the given shape and one track of sound before
// the picture, without either.
func Video(v media.Video) []byte {
	be := binary.BigEndian.AppendUint32
	mvhd := be(be(make([]byte, 12), 1000), uint32(v.Length/time.Millisecond))
	tkhd := func(w, h int) []byte {
		return be(be(make([]byte, 76), uint32(w)<<16), uint32(h)<<16)
	}
	return bytes.Join([][]byte{
		box("ftyp", []byte("isom\x00\x00\x02\x00")), box("mdat", make([]byte, 500)),
		box("moov", box("mvhd", mvhd, make([]byte, 80)), box("trak", box("tkhd", tkhd(0, 0))), box("trak", box("tkhd", tkhd(v.Width, v.Height)))),
	}, nil)
}
