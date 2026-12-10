// Package media reads from sound and video files what Telegram wants to be
// told about voice and video notes: how long they play and how large they
// are. It reads headers only, never the whole file.
package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"time"
)

// ErrFormat means the file is not of the kind asked about.
var ErrFormat = errors.New("media: not the expected format")

// tail is how much of an OGG file's end is searched for its last page; a
// page is never larger.
const tail = 65307 + 27

func readAt(r io.ReaderAt, off, n int64) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	} else if err != nil {
		return nil, ErrFormat
	}
	return buf, nil
}

// Voice returns how long an OGG file of Opus sound plays. Opus counts in
// samples of 48 kHz whatever the sound was.
func Voice(r io.ReaderAt, size int64) (time.Duration, error) {
	const head = 28 + 12 // a page's head with one segment, then OpusHead up to its pre-skip
	if size < head {
		return 0, ErrFormat
	}
	first, err := readAt(r, 0, head)
	if err != nil {
		return 0, err
	}
	if !bytes.HasPrefix(first, []byte("OggS")) || !bytes.HasPrefix(first[28:], []byte("OpusHead")) {
		return 0, ErrFormat
	}
	skip := uint64(binary.LittleEndian.Uint16(first[38:]))
	n := min(size, tail)
	end, err := readAt(r, size-n, n)
	if err != nil {
		return 0, err
	}
	last := bytes.LastIndex(end, []byte("OggS"))
	if last < 0 || last+14 > len(end) {
		return 0, ErrFormat
	}
	position := binary.LittleEndian.Uint64(end[last+6:])
	if position <= skip || position > 48000*24*3600 {
		return 0, nil // no sound, or nothing believable
	}
	return time.Duration(position-skip) * time.Second / 48000, nil
}

// Video is the shape of a video.
type Video struct {
	Width, Height int
	Length        time.Duration
}

// boxes calls f for each box of an MP4 file between from and to, with its
// kind and where its body is, until f returns false.
func boxes(r io.ReaderAt, from, to int64, f func(kind string, from, to int64) (bool, error)) error {
	for count := 0; from < to; count++ {
		if to-from < 8 || count > 10000 {
			return ErrFormat
		}
		head, err := readAt(r, from, 8)
		if err != nil {
			return err
		}
		body, size := from+8, int64(binary.BigEndian.Uint32(head))
		switch size {
		case 0: // to the end
			size = to - from
		case 1: // a long one
			if to-from < 16 {
				return ErrFormat
			}
			long, err := readAt(r, from+8, 8)
			if err != nil {
				return err
			}
			body, size = from+16, int64(binary.BigEndian.Uint64(long))
		}
		if size < body-from || size > to-from {
			return ErrFormat
		}
		more, err := f(string(head[4:]), body, from+size)
		if err != nil || !more {
			return err
		}
		from += size
	}
	return nil
}

// ReadVideo returns the shape of an MP4 video.
func ReadVideo(r io.ReaderAt, size int64) (Video, error) {
	var v Video
	err := boxes(r, 0, size, func(kind string, from, to int64) (bool, error) {
		if kind != "moov" {
			return true, nil
		}
		return false, boxes(r, from, to, func(kind string, from, to int64) (bool, error) {
			switch kind {
			case "mvhd":
				return true, v.length(r, from, to)
			case "trak":
				return true, boxes(r, from, to, func(kind string, from, to int64) (bool, error) {
					if kind != "tkhd" {
						return true, nil
					}
					return false, v.sides(r, from, to)
				})
			}
			return true, nil
		})
	})
	if err == nil && (v.Width <= 0 || v.Height <= 0) {
		err = ErrFormat
	}
	if err != nil {
		return Video{}, err
	}
	return v, nil
}

// length reads a movie's head: its time scale and duration, after dates of
// 4 bytes each or, in version 1, of 8.
func (v *Video) length(r io.ReaderAt, from, to int64) error {
	if to-from < 32 {
		return ErrFormat
	}
	b, err := readAt(r, from, 32)
	if err != nil {
		return err
	}
	scale, length := uint64(binary.BigEndian.Uint32(b[12:])), uint64(binary.BigEndian.Uint32(b[16:]))
	if b[0] == 1 {
		scale, length = uint64(binary.BigEndian.Uint32(b[20:])), binary.BigEndian.Uint64(b[24:])
	}
	if scale == 0 || length/scale > 24*3600 {
		return ErrFormat
	}
	v.Length = time.Duration(length*1000/scale) * time.Millisecond
	return nil
}

// sides reads a track's head: its width and height are its last 8 bytes,
// in 16.16 fixed point. A track of sound has none.
func (v *Video) sides(r io.ReaderAt, from, to int64) error {
	if to-from < 84 {
		return ErrFormat
	}
	b, err := readAt(r, to-8, 8)
	if err != nil {
		return err
	}
	if w, h := int(binary.BigEndian.Uint32(b)>>16), int(binary.BigEndian.Uint32(b[4:])>>16); w > 0 && h > 0 {
		v.Width, v.Height = w, h
	}
	return nil
}
