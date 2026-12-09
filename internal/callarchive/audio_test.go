package callarchive

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenTrackTrustsTheFileOverAStaleHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.wav")
	writeWav(t, path, 16000, 0, 8000)
	tr, err := openTrack(path)
	if err != nil {
		t.Fatal(err)
	}
	if tr.n != 16000 || tr.rate != 16000 || tr.off != 44 || tr.seconds() != 1 {
		t.Fatalf("track = %+v", tr)
	}
	bad := filepath.Join(t.TempDir(), "b.wav")
	_ = os.WriteFile(bad, []byte("not audio"), 0o600)
	if _, err := openTrack(bad); err == nil {
		t.Fatal("a non-WAV file was accepted")
	}
}

func TestInterleavePadsTheShorterTrack(t *testing.T) {
	dir := t.TempDir()
	writeWav(t, filepath.Join(dir, "c.wav"), 5000, 100, -1)
	writeWav(t, filepath.Join(dir, "k.wav"), 3, -100, -1)
	c, _ := openTrack(filepath.Join(dir, "c.wav"))
	k, _ := openTrack(filepath.Join(dir, "k.wav"))
	var out bytes.Buffer
	if err := interleave(&out, c, k); err != nil {
		t.Fatal(err)
	}
	b := out.Bytes()
	if len(b) != 5000*4 {
		t.Fatalf("got %d bytes", len(b))
	}
	sample := func(i, ch int) int16 { return int16(binary.LittleEndian.Uint16(b[i*4+ch*2:])) }
	if sample(0, 0) != 100 || sample(0, 1) != -100 || sample(2, 1) != -98 {
		t.Fatalf("first frames wrong: %d %d %d", sample(0, 0), sample(0, 1), sample(2, 1))
	}
	if sample(4999, 0) != 100+int16(4999%1000) || sample(3, 1) != 0 || sample(4999, 1) != 0 {
		t.Fatal("the shorter track was not padded with silence")
	}
}

func TestOggOpusSeconds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.ogg")
	if err := writeOgg(path, 312, 48000*3+312); err != nil {
		t.Fatal(err)
	}
	got, err := oggOpusSeconds(path)
	if err != nil || got != 3 {
		t.Fatalf("got %v, %v", got, err)
	}
	_ = os.WriteFile(path, []byte("nothing here"), 0o600)
	if _, err := oggOpusSeconds(path); err == nil {
		t.Fatal("a file with no pages was read")
	}
}

func TestEncodeRefusesAudioShorterThanTheLongerTrack(t *testing.T) {
	dir := t.TempDir()
	writeWav(t, filepath.Join(dir, "c.wav"), 16000*2, 0, -1)
	writeWav(t, filepath.Join(dir, "k.wav"), 16000*4, 0, -1)
	c, _ := openTrack(filepath.Join(dir, "c.wav"))
	k, _ := openTrack(filepath.Join(dir, "k.wav"))
	var pcm []byte
	secs, err := encodeTracks(context.Background(), fakeEncoder(&pcm, 0), c, k, filepath.Join(dir, "ok.ogg"))
	if err != nil || secs != 4 || len(pcm) != 16000*4*4 {
		t.Fatalf("secs=%v err=%v pcm=%d", secs, err, len(pcm))
	}
	// A quarter second short is tolerated; half a second is not.
	if _, err := encodeTracks(context.Background(), fakeEncoder(nil, 200*time.Millisecond), c, k, filepath.Join(dir, "a.ogg")); err != nil {
		t.Fatalf("a slightly short encode was refused: %v", err)
	}
	if _, err := encodeTracks(context.Background(), fakeEncoder(nil, 500*time.Millisecond), c, k, filepath.Join(dir, "b.ogg")); err == nil {
		t.Fatal("a short encode was accepted")
	}
	failing := func(context.Context, io.Reader, int, string) error { return errors.New("no encoder") }
	if _, err := encodeTracks(context.Background(), failing, c, k, filepath.Join(dir, "c.ogg")); err == nil {
		t.Fatal("a failed encode was accepted")
	}
}

// The one test that runs the real encoder, when there is one.
func TestFFmpegEncodesStereoOpus(t *testing.T) {
	bin := os.Getenv("KARMAX_TEST_FFMPEG")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("ffmpeg"); err != nil {
			t.Skip("ffmpeg not found")
		}
	}
	dir := t.TempDir()
	writeWav(t, filepath.Join(dir, "c.wav"), 16000*3, 0, -1)
	writeWav(t, filepath.Join(dir, "k.wav"), 16000*2, 0, -1)
	c, _ := openTrack(filepath.Join(dir, "c.wav"))
	k, _ := openTrack(filepath.Join(dir, "k.wav"))
	out := filepath.Join(dir, "audio.ogg")
	secs, err := encodeTracks(context.Background(), FFmpegEncoder(bin), c, k, out)
	if err != nil {
		if strings.Contains(err.Error(), "libopus") {
			t.Skipf("this ffmpeg has no libopus: %v", err)
		}
		t.Fatal(err)
	}
	if secs < 2.75 || secs > 3.5 {
		t.Fatalf("encoded %v seconds", secs)
	}
	b, _ := os.ReadFile(out)
	if len(b) < 27 || !bytes.Contains(b[:200], []byte("OpusHead")) || b[28+9] != 2 {
		t.Fatalf("not a stereo Ogg Opus file")
	}
}
