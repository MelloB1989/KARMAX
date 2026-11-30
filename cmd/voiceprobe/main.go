// voiceprobe drives the voice brain the way an integration does — the same
// protocol over the same socket — without placing a call. It is how the
// conversation can be exercised, timed and regressed without ringing anybody.
//
//	VOICEPROBE_PEER=<jid> VOICEPROBE_PEER_NAME=<name> go run ./cmd/voiceprobe "Who is Alice?" -wait 60 "bye"
//	VOICEPROBE_BRIEF="Tell them the review is done; ask whether to merge." … (an outgoing call with that purpose)
//
// The peer is who the brain believes is calling: the operator's own JID to
// probe as the operator, anyone else's to probe as a stranger.
//
// "-over <words>" says them across whatever the brain is saying.
// Each argument is spoken as one utterance; "-wait N" lingers N seconds so a
// handed-off task can come back as an unprompted say. A hangup from the brain
// ends the probe the way it ends a call.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
)

func main() {
	peer := os.Getenv("VOICEPROBE_PEER")
	if peer == "" {
		fmt.Println("set VOICEPROBE_PEER to the JID the call should come from (and VOICEPROBE_PEER_NAME to its name)")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws://127.0.0.1:9090/voice", nil)
	if err != nil {
		fmt.Println("dial:", err)
		os.Exit(1)
	}
	defer conn.CloseNow()

	send := func(m map[string]any) {
		data, _ := json.Marshal(m)
		if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
			fmt.Println("write:", err)
			os.Exit(1)
		}
	}
	// One reader, one channel: a Read with a timeout would close the socket.
	in := make(chan map[string]any, 16)
	go func() {
		defer close(in)
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var m map[string]any
			_ = json.Unmarshal(data, &m)
			in <- m
		}
	}()
	recv := func(within time.Duration) (map[string]any, bool) {
		select {
		case m, ok := <-in:
			return m, ok
		case <-time.After(within):
			return nil, false
		}
	}

	// VOICEPROBE_BRIEF makes it an outgoing call placed for that purpose: the
	// brain then opens from the brief instead of greeting.
	start := map[string]any{"type": "start", "call_id": "probe", "peer": peer,
		"peer_name": os.Getenv("VOICEPROBE_PEER_NAME"), "language": "en-IN", "direction": "incoming"}
	if brief := os.Getenv("VOICEPROBE_BRIEF"); brief != "" {
		start["direction"], start["brief"] = "outgoing", brief
	}
	send(start)
	// The brain says hello to the integration, then greets the caller.
	for {
		g, ok := recv(15 * time.Second)
		if !ok {
			break
		}
		if g["type"] == "say" {
			fmt.Printf("greeting: %v\n", g["text"])
			break
		}
	}

	id, seq := int64(0), int64(0)
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		if args[i] == "-wait" && i+1 < len(args) {
			secs, _ := time.ParseDuration(args[i+1] + "s")
			i++
			deadline := time.Now().Add(secs)
			for time.Now().Before(deadline) {
				m, ok := recv(time.Until(deadline))
				if !ok {
					break
				}
				fmt.Printf("[unprompted] %v -> %v\n", m["type"], m["text"])
				if m["type"] == "hangup" {
					fmt.Println("brain hung up")
					return
				}
			}
			continue
		}
		// "-over" says the next utterance over whatever the brain is saying:
		// heard while it speaks (the verdict says whether it should stop),
		// then settled as an interruption, as an integration does when the
		// person answering says "hello?" across the opening.
		over := false
		if args[i] == "-over" && i+1 < len(args) {
			over = true
			i++
			seq++
			send(map[string]any{"type": "hearing", "seq": seq, "text": args[i], "speaking": true})
			for {
				m, ok := recv(5 * time.Second)
				if !ok {
					fmt.Printf("[no verdict] %q\n", args[i])
					break
				}
				if m["type"] == "verdict" {
					fmt.Printf("[heard over the reply] %q -> stop=%v respond=%v\n", args[i], m["stop"], m["respond"])
					break
				}
				if m["type"] == "say" {
					fmt.Printf("[still speaking] %v\n", m["text"])
				}
			}
		}
		id++
		start := time.Now()
		send(map[string]any{"type": "utterance", "id": id, "text": args[i], "interrupted": over})
		// A reply is an ack, then its sentences as they are generated, then
		// (when there were several) a flush. What a caller waits for is the
		// first sentence; the reply is over at the flush, or once nothing
		// more has come for a moment.
		var first time.Duration
		var said []string
		hung := false
		wait := 60 * time.Second
	reply:
		for {
			m, ok := recv(wait)
			if !ok {
				break
			}
			switch m["type"] {
			case "say":
				if f, _ := m["for"].(float64); int64(f) != id {
					fmt.Printf("[unprompted] say -> %v\n", m["text"])
					continue
				}
				if first == 0 {
					first = time.Since(start)
				}
				said = append(said, fmt.Sprint(m["text"]))
				wait = 1500 * time.Millisecond
			case "flush":
				// The opening's own flush is not this utterance's.
				if f, _ := m["for"].(float64); int64(f) != id {
					continue
				}
				break reply
			case "hangup":
				hung = true
				break reply
			case "ignore":
				fmt.Printf("[ignored] %q\n", args[i])
				break reply
			}
		}
		if len(said) == 0 && !hung {
			fmt.Printf("[no reply] %q\n", args[i])
			continue
		}
		fmt.Printf("[first words %5.2fs, done %5.2fs] %q -> %q\n", first.Seconds(), time.Since(start).Seconds(), args[i], strings.Join(said, " "))
		if !hung {
			// A hangup follows its goodbye as a second frame.
			if m, ok := recv(400 * time.Millisecond); ok && m["type"] == "hangup" {
				hung = true
			}
		}
		if hung {
			fmt.Println("brain hung up")
			return
		}
	}
	send(map[string]any{"type": "ended", "reason": "probe done"})
}
