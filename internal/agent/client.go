package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrUnknown means hoist could not learn whether a task ran or how it ended.
var ErrUnknown = errors.New("outcome unknown")

// ProbeError is a probe that showed the agent does not run at its URL.
type ProbeError struct{ Reason string }

func (e *ProbeError) Error() string { return e.Reason }

// Client talks to one uploaded agent. Requests are numbered; the script
// refuses a number it has seen.
type Client struct {
	// HTTP must not follow redirects and has no overall timeout: contexts bound the requests.
	HTTP   *http.Client
	URL    string // the script's URL, below the target's url
	Script *Script
	// ReadStatus reads the agent's status file over the run's own
	// connection; an error matching fs.ErrNotExist when there is none.
	ReadStatus func(ctx context.Context) ([]byte, error)
	// Grace is how long a broken-off request may take to show up in the
	// status file; Poll is the wait between reads.
	Grace, Poll time.Duration

	mu  sync.Mutex
	seq int64
}

// ProbeTimeout bounds the probe and the shutdown request.
const ProbeTimeout = 60 * time.Second

func (c *Client) send(ctx context.Context, r Request) (*http.Response, int64, error) {
	c.mu.Lock()
	c.seq++
	seq := c.seq
	c.mu.Unlock()
	r.Lock = c.Script.Lock
	body, err := json.Marshal(r)
	if err != nil {
		return nil, seq, err
	}
	n := make([]byte, 16)
	if _, err := rand.Read(n); err != nil {
		return nil, seq, err
	}
	nonce := hex.EncodeToString(n)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, seq, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "identity") // a compressing proxy would hold the stream back
	req.Header.Set(HeaderSeq, strconv.FormatInt(seq, 10))
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, Sign(c.Script.Key, c.Script.Name(), seq, nonce, body))
	resp, err := c.HTTP.Do(req)
	return resp, seq, err
}

func isStream(resp *http.Response) bool {
	t, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return resp.StatusCode == http.StatusOK && t == "application/x-ndjson"
}

var errBrokenOff = errors.New("the answer ended before the result")

// read passes output lines to out until the signed result.
func (c *Client) read(r io.Reader, seq int64, out io.Writer) (d Done, lines int, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(raw)) > 0 {
			var e Event
			if jerr := json.Unmarshal(raw, &e); jerr != nil {
				return d, lines, fmt.Errorf("the agent's answer is damaged: %v", jerr)
			}
			switch e.T {
			case "line":
				lines++
				if out != nil {
					io.WriteString(out, e.S+"\n")
				}
			case "done":
				d, err := OpenDone(c.Script.Key, e.Body, e.MAC, seq)
				return d, lines, err
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errBrokenOff
			}
			return d, lines, err
		}
	}
}

// Probe is the first request: it shows that PHP runs the script and what
// the host allows. Any other answer is a ProbeError.
func (c *Client) Probe(ctx context.Context) (*Probe, error) {
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	resp, seq, err := c.send(ctx, Request{Action: "probe"})
	if err != nil {
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, &ProbeError{Reason: fmt.Sprintf("could not reach the agent: %v", err)}
	}
	defer resp.Body.Close()
	if isStream(resp) {
		d, _, err := c.read(resp.Body, seq, nil)
		switch {
		case err != nil:
			return nil, &ProbeError{Reason: "the agent's first answer was cut off: " + err.Error()}
		case d.Code != 0:
			return nil, &ProbeError{Reason: d.Error}
		case d.Info == nil:
			return nil, &ProbeError{Reason: "the agent did not describe the host"}
		}
		return d.Info, nil
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, &ProbeError{Reason: fmt.Sprintf("the request was redirected (%s to %s)", resp.Status, resp.Header.Get("Location"))}
	case bytes.Contains(head, []byte("<?php")) || bytes.Contains(head, []byte("HoistAgent")):
		// Never quote it: without public_dir the script holds the key.
		return nil, &ProbeError{Reason: "the server sent the agent's PHP source instead of running it: PHP does not run there"}
	case resp.StatusCode == http.StatusNotFound:
		return nil, &ProbeError{Reason: "the agent was not found (404 Not Found)"}
	case resp.StatusCode >= 500:
		return nil, &ProbeError{Reason: fmt.Sprintf("PHP failed to run the agent (%s; it needs PHP 7.4 or later)%s", resp.Status, start(head))}
	}
	return nil, &ProbeError{Reason: fmt.Sprintf("the answer was not the agent's (%s, %s)%s", resp.Status, resp.Header.Get("Content-Type"), start(head))}
}

// start is the beginning of an answer for an error message.
func start(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if s == "" {
		return ""
	}
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return ": " + strconv.Quote(s)
}

// Run performs action index of the script and passes its output lines to
// out. When the request breaks off (a proxy's 502 or 504, a dropped
// connection), the result comes from the status file; when that cannot
// tell either, the error wraps ErrUnknown.
func (c *Client) Run(ctx context.Context, index int, env map[string]string, out io.Writer) (Done, error) {
	resp, seq, err := c.send(ctx, Request{Action: "task", Task: &index, Env: env})
	var cause error
	refused, lines := false, 0
	if err == nil {
		if isStream(resp) {
			var d Done
			d, lines, err = c.read(resp.Body, seq, out)
			resp.Body.Close()
			if err == nil {
				return d, nil
			}
			cause = err
		} else {
			cause = fmt.Errorf("the server answered %s", resp.Status)
			refused = resp.StatusCode == http.StatusNotFound
			resp.Body.Close()
		}
	} else {
		cause = err
	}
	if ctx.Err() != nil {
		return Done{}, fmt.Errorf("%w; the task may still be running on the server", ctx.Err())
	}
	return c.recover(ctx, seq, lines, out, cause, refused)
}

// recover reads the status file until it shows the result of request seq.
func (c *Client) recover(ctx context.Context, seq int64, seen int, out io.Writer, cause error, refused bool) (Done, error) {
	if c.ReadStatus == nil {
		return Done{}, fmt.Errorf("%w: %v", ErrUnknown, cause)
	}
	if !refused && out != nil {
		fmt.Fprintf(out, "(hoist: the request broke off: %v; reading the result from the status file)\n", cause)
	}
	grace, poll := c.Grace, c.Poll
	if grace <= 0 {
		grace = time.Minute
	}
	if poll <= 0 {
		poll = 2 * time.Second
	}
	began, started := time.Now(), false
	for {
		// A missing or unreadable file tells nothing yet; the grace period and ctx end the wait.
		raw, err := c.ReadStatus(ctx)
		var st Status
		if err == nil && json.Unmarshal(raw, &st) == nil && st.Seq == seq {
			started = true
			first := st.Lines - len(st.Tail)
			for i, l := range st.Tail {
				if n := first + i + 1; n > seen {
					if out != nil {
						io.WriteString(out, l+"\n")
					}
					seen = n
				}
			}
			if st.State == "done" {
				d, err := OpenDone(c.Script.Key, st.Body, st.MAC, seq)
				if err != nil {
					return Done{}, fmt.Errorf("%w: %v", ErrUnknown, err)
				}
				return d, nil
			}
		}
		switch {
		case refused && !started:
			return Done{}, fmt.Errorf("the agent refused the request (%v): it expired, or the deploy lock is no longer this run's", cause)
		case !started && time.Since(began) > grace:
			return Done{}, fmt.Errorf("%w: the request broke off (%v) and the task never showed up in the status file", ErrUnknown, cause)
		}
		t := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return Done{}, fmt.Errorf("%w: the request broke off (%v) and the task was still running when hoist stopped waiting (%v)", ErrUnknown, cause, ctx.Err())
		case <-t.C:
		}
	}
}

// Shutdown asks the script to remove itself and its files.
func (c *Client) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, seq, err := c.send(ctx, Request{Action: "shutdown"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !isStream(resp) {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	_, _, err = c.read(resp.Body, seq, nil)
	return err
}
