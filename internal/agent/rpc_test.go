package agent

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"
)

// fakePi is a minimal pi RPC stand-in: answers every request with success
// and emits one event per prompt.
type fakePi struct {
	in  io.Writer
	out *bufio.Reader

	mu     sync.Mutex
	t      *testing.T
	lineN  int
	stdout io.WriteCloser
}

func newFakePi(t *testing.T) (*fakePi, io.Reader) {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	t.Cleanup(func() { stdinW.Close(); stdoutW.Close() })
	fp := &fakePi{in: stdinW, out: bufio.NewReader(stdinR), t: t, stdout: stdoutW}
	go fp.serve()
	return fp, stdoutR
}

// serve reads our host's JSON lines and replies like pi would.
func (fp *fakePi) serve() {
	sc := bufio.NewScanner(fp.out)
	for sc.Scan() {
		var msg struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Msg  string `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Type {
		case "prompt":
			// event first (no id), then the response
			fp.emit(`{"type":"agent_start"}`)
			fp.emit(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hi "}}`)
			fp.emit(`{"type":"agent_settled","aborted":false}`)
			fp.reply(msg.ID, "prompt", `{"disposition":"started"}`)
		default:
			fp.reply(msg.ID, msg.Type, `{"ok":true}`)
		}
	}
}

func (fp *fakePi) emit(event string) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	if _, err := io.WriteString(fp.stdout, event+"\n"); err != nil {
		_ = err
	}
}

func (fp *fakePi) reply(id, command, data string) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	line := `{"id":"` + id + `","type":"response","command":"` + command + `","success":true,"data":` + data + `}`
	if _, err := io.WriteString(fp.stdout, line+"\n"); err != nil {
		_ = err
	}
}

func newTestSession(t *testing.T) (*Session, *fakePi) {
	t.Helper()
	fp, stdout := newFakePi(t)
	s := newSession(nil, &nopWriteCloser{fp.in}, stdout, nilReader{}, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	t.Cleanup(s.Close)
	return s, fp
}

type nopWriteCloser struct{ w io.Writer }

func (n *nopWriteCloser) Write(p []byte) (int, error) { return n.w.Write(p) }
func (n *nopWriteCloser) Close() error                { return nil }

type nilReader struct{}

func (nilReader) Read([]byte) (int, error) { return 0, io.EOF }

func TestRequestResponseCorrelation(t *testing.T) {
	s, _ := newTestSession(t)
	raw, err := s.Request(nil, "get_state", nil)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	var resp struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Command string `json:"command"`
		Success bool   `json:"success"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Command != "get_state" || !resp.Success {
		t.Errorf("resp = %+v", resp)
	}
}

func TestPromptEventsReachSubscriber(t *testing.T) {
	s, _ := newTestSession(t)
	events, unsub := s.Subscribe()
	defer unsub()

	if err := s.Prompt(nil, "hello"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	want := map[string]bool{"agent_start": false, "message_update": false, "agent_settled": false}
	deadline := time.After(2 * time.Second)
	for len(want) > 0 {
		select {
		case raw := <-events:
			var probe struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &probe) == nil {
				if _, ok := want[probe.Type]; ok {
					want[probe.Type] = true
					delete(want, probe.Type)
				}
			}
		case <-deadline:
			t.Fatalf("missing events: %v", want)
		}
	}
}

func TestConcurrentRequests(t *testing.T) {
	s, _ := newTestSession(t)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			_, err := s.Request(nil, "get_state", nil)
			errs <- err
		}()
	}
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent Request: %v", err)
		}
	}
}

func TestRestartClosesSubscribers(t *testing.T) {
	s, _ := newTestSession(t)
	early, detach := s.Subscribe()
	defer detach()
	go s.Close()
	parallel, detachParallel := s.Subscribe()
	defer detachParallel()
	<-s.Done
	late, detachLate := s.Subscribe()
	defer detachLate()
	for _, ch := range []<-chan []byte{early, parallel, late} {
		select {
		case _, open := <-ch:
			if open {
				t.Fatal("unexpected event")
			}
		case <-time.After(time.Second):
			t.Fatal("subscriber remained open after shutdown")
		}
	}
	if _, err := s.Request(nil, "get_state", nil); err == nil {
		t.Fatal("closed session accepted request")
	}
}
