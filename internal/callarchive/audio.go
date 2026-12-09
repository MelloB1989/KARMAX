package callarchive

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Encoder writes interleaved stereo s16le pcm at rate to out as Ogg Opus.
type Encoder func(ctx context.Context, pcm io.Reader, rate int, out string) error

// FFmpegEncoder encodes with ffmpeg at about 32 kbps.
func FFmpegEncoder(bin string) Encoder {
	return func(ctx context.Context, pcm io.Reader, rate int, out string) error {
		cmd := exec.CommandContext(ctx, bin, "-hide_banner", "-loglevel", "error",
			"-f", "s16le", "-ar", strconv.Itoa(rate), "-ac", "2", "-i", "pipe:0",
			"-c:a", "libopus", "-b:a", "32k", "-application", "voip", "-y", out)
		cmd.Stdin = pcm
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if len(msg) > 400 {
				msg = msg[len(msg)-400:]
			}
			return fmt.Errorf("ffmpeg: %w: %s", err, msg)
		}
		return nil
	}
}

// track is one recorder WAV: mono s16le from off for n samples.
type track struct {
	path string
	rate int
	off  int64
	n    int64
}

func (t track) seconds() float64 {
	if t.rate == 0 {
		return 0
	}
	return float64(t.n) / float64(t.rate)
}

// openTrack reads a WAV's layout. The data length comes from the file, not the header,
// since a recorder killed mid-call leaves a header up to half a second stale.
func openTrack(path string) (track, error) {
	t := track{path: path}
	f, err := os.Open(path)
	if err != nil {
		return t, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return t, err
	}
	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return t, errors.New("not a WAV file")
	}
	pos := int64(12)
	fmtSeen := false
	for {
		var ch [8]byte
		if _, err := f.ReadAt(ch[:], pos); err != nil {
			return t, errors.New("no data chunk")
		}
		id, size := string(ch[0:4]), int64(binary.LittleEndian.Uint32(ch[4:8]))
		switch id {
		case "fmt ":
			var fm [16]byte
			if _, err := f.ReadAt(fm[:], pos+8); err != nil {
				return t, errors.New("short fmt chunk")
			}
			format := binary.LittleEndian.Uint16(fm[0:2])
			channels := binary.LittleEndian.Uint16(fm[2:4])
			rate := binary.LittleEndian.Uint32(fm[4:8])
			bits := binary.LittleEndian.Uint16(fm[14:16])
			if format != 1 || channels != 1 || bits != 16 || rate == 0 {
				return t, fmt.Errorf("not mono 16-bit pcm (format %d, %d channels, %d bits)", format, channels, bits)
			}
			t.rate = int(rate)
			fmtSeen = true
		case "data":
			if !fmtSeen {
				return t, errors.New("data before fmt")
			}
			t.off = pos + 8
			t.n = (st.Size() - t.off) / 2
			if t.n < 0 {
				t.n = 0
			}
			return t, nil
		}
		pos += 8 + size + size%2
	}
}

// interleave writes left and right as one stereo stream, padding the shorter with silence.
func interleave(w io.Writer, left, right track) error {
	n := max(left.n, right.n)
	open := func(t track) (*bufio.Reader, func(), error) {
		if t.n == 0 {
			return nil, func() {}, nil
		}
		f, err := os.Open(t.path)
		if err != nil {
			return nil, func() {}, err
		}
		if _, err := f.Seek(t.off, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, func() {}, err
		}
		return bufio.NewReaderSize(io.LimitReader(f, t.n*2), 64*1024), func() { _ = f.Close() }, nil
	}
	lr, lclose, err := open(left)
	if err != nil {
		return err
	}
	defer lclose()
	rr, rclose, err := open(right)
	if err != nil {
		return err
	}
	defer rclose()
	const chunk = 4096
	lbuf, rbuf := make([]byte, chunk*2), make([]byte, chunk*2)
	out := make([]byte, chunk*4)
	fill := func(r *bufio.Reader, have int64, i int64, k int, buf []byte) error {
		clear(buf[:k*2])
		if r == nil || i >= have {
			return nil
		}
		m := min(int64(k), have-i)
		_, err := io.ReadFull(r, buf[:m*2])
		return err
	}
	for i := int64(0); i < n; i += chunk {
		k := int(min(chunk, n-i))
		if err := fill(lr, left.n, i, k, lbuf); err != nil {
			return err
		}
		if err := fill(rr, right.n, i, k, rbuf); err != nil {
			return err
		}
		for s := 0; s < k; s++ {
			copy(out[s*4:s*4+2], lbuf[s*2:s*2+2])
			copy(out[s*4+2:s*4+4], rbuf[s*2:s*2+2])
		}
		if _, err := w.Write(out[:k*4]); err != nil {
			return err
		}
	}
	return nil
}

// encodeTracks makes audio.ogg from the two tracks, caller left and assistant right,
// and returns its length, refusing one shorter than the longer track by more than a quarter second.
func encodeTracks(ctx context.Context, enc Encoder, caller, assistant track, out string) (float64, error) {
	rate := caller.rate
	if rate == 0 {
		rate = assistant.rate
	}
	if caller.rate != 0 && assistant.rate != 0 && caller.rate != assistant.rate {
		return 0, fmt.Errorf("tracks differ in rate (%d and %d)", caller.rate, assistant.rate)
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(interleave(pw, caller, assistant)) }()
	err := enc(ctx, pr, rate, out)
	_ = pr.CloseWithError(errors.New("encoder finished"))
	if err != nil {
		return 0, err
	}
	got, err := oggOpusSeconds(out)
	if err != nil {
		return 0, fmt.Errorf("encoded audio unreadable: %w", err)
	}
	want := max(caller.seconds(), assistant.seconds())
	if got < want-0.25 {
		return got, fmt.Errorf("encoded audio is %.2fs, the longer track %.2fs", got, want)
	}
	return got, nil
}

// oggOpusSeconds is an Ogg Opus file's length: its last granule position less the pre-skip, at 48 kHz.
func oggOpusSeconds(path string) (float64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var preskip int64 = -1
	last := int64(-1)
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte("OggS"))
		if j < 0 {
			break
		}
		p := i + j
		if p+27 > len(b) {
			break
		}
		nseg := int(b[p+26])
		if p+27+nseg > len(b) {
			break
		}
		plen := 0
		for _, s := range b[p+27 : p+27+nseg] {
			plen += int(s)
		}
		body := p + 27 + nseg
		if body+plen > len(b) {
			break
		}
		payload := b[body : body+plen]
		if preskip < 0 {
			if len(payload) < 19 || string(payload[0:8]) != "OpusHead" {
				return 0, errors.New("not an Ogg Opus stream")
			}
			preskip = int64(binary.LittleEndian.Uint16(payload[10:12]))
		}
		if g := int64(binary.LittleEndian.Uint64(b[p+6 : p+14])); g >= 0 {
			last = g
		}
		i = body + plen
	}
	if preskip < 0 || last < 0 {
		return 0, errors.New("no Ogg pages")
	}
	return float64(max(last-preskip, 0)) / 48000, nil
}
