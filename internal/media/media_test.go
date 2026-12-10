package media_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/media"
	"github.com/i-Naji/gramux/internal/media/mediatest"
)

func voice(data []byte) (time.Duration, error) {
	return media.Voice(bytes.NewReader(data), int64(len(data)))
}

func video(data []byte) (media.Video, error) {
	return media.ReadVideo(bytes.NewReader(data), int64(len(data)))
}

// How long a voice note plays is in its last page: the position there, less
// what the decoder skips at the start, at 48 kHz.
func TestAVoiceNotesLength(t *testing.T) {
	for _, want := range []time.Duration{0, 3 * time.Second, 95*time.Second + 500*time.Millisecond} {
		got, err := voice(mediatest.Voice(want))
		if err != nil || got != want {
			t.Errorf("%s: %s %v", want, got, err)
		}
	}
	opus := mediatest.Voice(time.Second)
	for name, data := range map[string][]byte{
		"nothing": nil, "an mp3": []byte("ID3\x03 and more"), "cut short": opus[:20],
		"ogg with vorbis": bytes.Replace(opus, []byte("OpusHead"), []byte("\x01vorbis\x00"), 1),
	} {
		if _, err := voice(data); !errors.Is(err, media.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAVideosShape(t *testing.T) {
	want := media.Video{Width: 384, Height: 384, Length: 12*time.Second + 500*time.Millisecond}
	if got, err := video(mediatest.Video(want)); err != nil || got != want {
		t.Errorf("%+v %v, want %+v", got, err, want)
	}
	whole := mediatest.Video(want)
	// A box that claims to be larger than the file, or smaller than its own
	// head, is no reason to read on.
	long, short := bytes.Clone(whole), bytes.Clone(whole)
	at := bytes.Index(whole, []byte("moov")) - 4
	binary.BigEndian.PutUint32(long[at:], math.MaxUint32)
	binary.BigEndian.PutUint32(short[at:], 3)
	for name, data := range map[string][]byte{
		"nothing": nil, "a picture": []byte("\xff\xd8\xff\xe0 and so on and on"), "cut short": whole[:len(whole)-30],
		"a box too long": long, "a box too short": short,
	} {
		if _, err := video(data); !errors.Is(err, media.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func FuzzMedia(f *testing.F) {
	f.Add(mediatest.Voice(time.Second))
	f.Add(mediatest.Video(media.Video{Width: 2, Height: 2, Length: time.Second}))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = voice(data)
		_, _ = video(data)
	})
}
