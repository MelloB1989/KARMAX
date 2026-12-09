package callarchive

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeWav writes a mono 16 kHz s16le WAV whose samples count up from base; declared overrides the data size in the header.
func writeWav(t *testing.T, path string, samples int, base int16, declared int) {
	t.Helper()
	var b bytes.Buffer
	data := samples * 2
	if declared < 0 {
		declared = data
	}
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+declared))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(16000))
	_ = binary.Write(&b, binary.LittleEndian, uint32(32000))
	_ = binary.Write(&b, binary.LittleEndian, uint16(2))
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(declared))
	for i := 0; i < samples; i++ {
		_ = binary.Write(&b, binary.LittleEndian, base+int16(i%1000))
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeOgg writes the pages an Ogg Opus reader needs: OpusHead, then one audio page at granule.
func writeOgg(path string, preskip uint16, granule int64) error {
	page := func(gran int64, payload []byte) []byte {
		var p bytes.Buffer
		p.WriteString("OggS")
		p.WriteByte(0)
		p.WriteByte(0)
		_ = binary.Write(&p, binary.LittleEndian, gran)
		_ = binary.Write(&p, binary.LittleEndian, uint32(1))
		_ = binary.Write(&p, binary.LittleEndian, uint32(0))
		_ = binary.Write(&p, binary.LittleEndian, uint32(0))
		var segs []byte
		for n := len(payload); ; n -= 255 {
			if n >= 255 {
				segs = append(segs, 255)
				continue
			}
			segs = append(segs, byte(n))
			break
		}
		p.WriteByte(byte(len(segs)))
		p.Write(segs)
		p.Write(payload)
		return p.Bytes()
	}
	var head bytes.Buffer
	head.WriteString("OpusHead")
	head.WriteByte(1)
	head.WriteByte(2)
	_ = binary.Write(&head, binary.LittleEndian, preskip)
	_ = binary.Write(&head, binary.LittleEndian, uint32(16000))
	_ = binary.Write(&head, binary.LittleEndian, int16(0))
	head.WriteByte(0)
	var out bytes.Buffer
	out.Write(page(0, head.Bytes()))
	out.Write(page(0, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")))
	out.Write(page(granule, bytes.Repeat([]byte{0xfc}, 300)))
	return os.WriteFile(path, out.Bytes(), 0o600)
}

// fakeEncoder reads the pcm it is given and writes an Ogg as long as it, less short.
func fakeEncoder(got *[]byte, short time.Duration) Encoder {
	return func(_ context.Context, pcm io.Reader, rate int, out string) error {
		b, err := io.ReadAll(pcm)
		if err != nil {
			return err
		}
		if got != nil {
			*got = b
		}
		frames := int64(len(b)/4) - int64(short.Seconds()*float64(rate))
		return writeOgg(out, 312, max(frames, 0)*48000/int64(rate)+312)
	}
}

// fakeCall is a recorder folder.
type fakeCall struct {
	root, id, provider, direction, peer, outcome string
	start                                        time.Time
	dur                                          time.Duration
	caller, assistant                            int
	events                                       []map[string]any
}

func (c fakeCall) dir() string {
	return filepath.Join(c.root, c.start.Format("2006-01-02"), c.start.Format("150405")+"_"+c.id)
}

// write lays the folder out as the recorder does, with every file older than settle unless fresh.
func (c fakeCall) write(t *testing.T, fresh bool) string {
	t.Helper()
	dir := c.dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeWav(t, filepath.Join(dir, "caller.wav"), c.caller, 100, -1)
	writeWav(t, filepath.Join(dir, "karmax.wav"), c.assistant, -100, -1)
	var evs bytes.Buffer
	for _, e := range c.events {
		at := c.start.Add(time.Duration(e["at"].(float64) * float64(time.Second)))
		m := map[string]any{"ts": at.Format(time.RFC3339Nano)}
		for k, v := range e {
			if k != "at" {
				m[k] = v
			}
		}
		b, _ := json.Marshal(m)
		evs.Write(append(b, '\n'))
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), evs.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{
		"call_id": c.id, "direction": c.direction, "peer": c.peer, "outcome": c.outcome,
		"started_at": c.start.Format(time.RFC3339Nano), "ended_at": c.start.Add(c.dur).Format(time.RFC3339Nano),
		"duration_s":     c.dur.Seconds(),
		"caller_seconds": float64(c.caller) / 16000, "karmax_seconds": float64(c.assistant) / 16000,
	}
	if c.provider != "" {
		meta["provider"] = c.provider
	}
	b, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	when := c.start.Add(c.dur + time.Second)
	if fresh {
		when = time.Now()
	}
	des, _ := os.ReadDir(dir)
	for _, de := range des {
		_ = os.Chtimes(filepath.Join(dir, de.Name()), when, when)
	}
	return dir
}

// evt is one event for a fakeCall, at seconds from the start.
func evt(at float64, kind string, kv ...any) map[string]any {
	m := map[string]any{"at": at, "kind": kind}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// snapshot is every file under dir with its bytes and time, to prove a source is never touched.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		out[p] = string(b) + "|" + info.ModTime().String()
		return nil
	})
	return out
}
