// Package nabu is the client of Nabu, the corporate agent platform
// (FTR.HMR.CMN-0006 arch §4, FTR.NAB.CMN-0001 tech §5): Hammurapi is a service
// client of Nabu. It exchanges its credentials for a short client token,
// acts on behalf of users by delegation (Nabu-On-Behalf-Of), starts runs of
// service agents and reads their events, and verifies the JWTs Nabu signs when
// its personal agents call Hammurapi's MCP.
package nabu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DelegationHeader carries the email of the user Hammurapi acts for.
const DelegationHeader = "Nabu-On-Behalf-Of"

// Client calls Nabu.
type Client struct {
	URL          string
	ClientID     string
	ClientSecret string
	HTTP         *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
	lastOK  time.Time
}

// LastOK is when Nabu last answered this process without a 5xx; zero — not
// yet (FTR.HMR.CMN-0007 tech §6: lastOkAt).
func (c *Client) LastOK() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastOK
}

// New creates a client; it is nil when Nabu is not configured.
func New(baseURL, clientID, secret string) *Client {
	if baseURL == "" {
		return nil
	}
	return &Client{URL: strings.TrimRight(baseURL, "/"), ClientID: clientID, ClientSecret: secret,
		HTTP: &http.Client{Timeout: 0}}
}

// APIError is an error answer of Nabu with its stable code.
type APIError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *APIError) Error() string { return fmt.Sprintf("nabu %d %s: %s", e.Status, e.Code, e.Message) }

// ErrUnavailable means Nabu did not answer (nabu_unavailable).
var ErrUnavailable = errors.New("nabu is unavailable")

// Token returns a valid client token (cached until shortly before expiry).
func (c *Client) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Until(c.expires) > time.Minute {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.ClientID, c.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var t struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t)
	if resp.StatusCode/100 != 2 || t.AccessToken == "" {
		if resp.StatusCode >= 500 {
			return "", fmt.Errorf("%w: token %d", ErrUnavailable, resp.StatusCode)
		}
		return "", &APIError{Status: resp.StatusCode, Code: "nabu_auth_failed", Message: "Nabu refused the client credentials: " + t.Error}
	}
	c.token, c.expires = t.AccessToken, time.Now().Add(time.Duration(t.ExpiresIn)*time.Second)
	return c.token, nil
}

// Request performs a request; onBehalf is the email of the delegated user ("" — the client itself).
func (c *Client) Request(ctx context.Context, method, path, onBehalf string, body io.Reader, contentType string) (*http.Response, error) {
	tok, err := c.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if onBehalf != "" {
		req.Header.Set(DelegationHeader, onBehalf)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	c.mu.Lock()
	if resp.StatusCode == http.StatusUnauthorized {
		c.token = ""
	}
	if resp.StatusCode < 500 {
		c.lastOK = time.Now()
	}
	c.mu.Unlock()
	return resp, nil
}

// Do sends JSON and decodes the JSON answer into out (nil — ignore).
func (c *Client) Do(ctx context.Context, method, path, onBehalf string, in, out any) error {
	var body io.Reader
	ct := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ct = bytes.NewReader(b), "application/json"
	}
	resp, err := c.Request(ctx, method, path, onBehalf, body, ct)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return Decode(resp, out)
}

// Decode turns an answer into out or an *APIError; 5xx are ErrUnavailable.
func Decode(resp *http.Response, out any) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Details map[string]any `json:"details"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		if resp.StatusCode >= 500 { // retried, whatever the code (R2, R11)
			return fmt.Errorf("%w: %d %s %s", ErrUnavailable, resp.StatusCode, e.Error.Code, e.Error.Message)
		}
		return &APIError{Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message, Details: e.Error.Details}
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

// ─── service agents (tech §3.3–3.4) ─────────────────────────────────

// Agent is a service agent allowed to the client.
type Agent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Workspace   string `json:"workspace"`
	// FTR.HMR.CMN-0007 tech §3.3: the sandbox of a code agent.
	WorkspaceProfile string   `json:"workspaceProfile"`
	Proxies          []string `json:"proxies"`
}

// Agents lists the service agents allowed to Hammurapi.
func (c *Client) Agents(ctx context.Context) ([]Agent, error) {
	var out struct {
		Items []Agent `json:"items"`
	}
	err := c.Do(ctx, http.MethodGet, "/client/v1/agents", "", nil, &out)
	return out.Items, err
}

// CallerMCP is an MCP server passed to a run (Hammurapi's own MCP with the task token).
type CallerMCP struct {
	Name    string            `json:"name"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// RunInput is the body of a run.
type RunInput struct {
	Input          string          `json:"input"`
	Context        json.RawMessage `json:"context,omitempty"`
	CallerMCP      []CallerMCP     `json:"callerMcp,omitempty"`
	Initiator      string          `json:"initiator,omitempty"`
	IdempotencyKey string          `json:"idempotencyKey,omitempty"`
	// Files is the upload with the working copy (FTR.HMR.CMN-0007 tech §2.2).
	Files string `json:"files,omitempty"`
	// Check is the readiness check of the run (FTR.HMR.CMN-0008 R5).
	Check *RunCheck `json:"check,omitempty"`
}

// RunCheck is the check block of a run.
type RunCheck struct {
	Command    string `json:"command"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
	MaxRepairs int    `json:"maxRepairs,omitempty"`
}

// CheckResult is the result of the check of a run (FTR.HMR.CMN-0008 tech §2.1).
type CheckResult struct {
	Status      string `json:"status"` // passed | failed | unavailable | not_run
	Reason      string `json:"reason,omitempty"`
	Command     string `json:"command"`
	Attempts    int    `json:"attempts"`
	MaxAttempts int    `json:"maxAttempts"`
	ExitCode    *int   `json:"exitCode,omitempty"`
	OutputTail  string `json:"outputTail,omitempty"`
	DurationMs  int64  `json:"durationMs"`
}

// Started is the answer of a run start.
type Started struct {
	RunID       string `json:"runId"`
	EventsURL   string `json:"eventsUrl"`
	EventsToken string `json:"eventsToken"`
}

// StartRun starts a run of a service agent.
func (c *Client) StartRun(ctx context.Context, agent string, in RunInput) (*Started, error) {
	var out Started
	err := c.Do(ctx, http.MethodPost, "/client/v1/agents/"+url.PathEscape(agent)+"/runs", "", in, &out)
	return &out, err
}

// Upload is the answer of PUT /client/v1/uploads/{id}.
type Upload struct {
	ID    string `json:"id"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// UploadFiles streams the tar.gz of a working copy (FTR.HMR.CMN-0007 tech
// §2.1). A copy over the limits is *APIError workspace_too_large with the
// counts in Details.
func (c *Client) UploadFiles(ctx context.Context, id string, body io.Reader) (*Upload, error) {
	resp, err := c.Request(ctx, http.MethodPut, "/client/v1/uploads/"+url.PathEscape(id), "", body, "application/gzip")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out Upload
	return &out, Decode(resp, &out)
}

// Run is the state of a run (GET /client/v1/runs/{id}).
type Run struct {
	ID         string          `json:"id"`
	Agent      string          `json:"agent"`
	Status     string          `json:"status"` // queued | running | succeeded | failed | cancelled
	Summary    *string         `json:"summary"`
	ErrorClass *string         `json:"errorClass"`
	ErrorText  *string         `json:"errorText"`
	Usage      json.RawMessage `json:"usage"`
	Changes    *struct {
		Files int `json:"files"`
	} `json:"changes"`
	Check      *CheckResult `json:"check"`
	StopReason *string      `json:"stopReason"`
}

// GetRun reads a run.
func (c *Client) GetRun(ctx context.Context, runID string) (*Run, error) {
	var out Run
	err := c.Do(ctx, http.MethodGet, "/client/v1/runs/"+url.PathEscape(runID), "", nil, &out)
	return &out, err
}

// Changes opens the archive of changes of a finished run (tech §2.3).
func (c *Client) Changes(ctx context.Context, runID string) (io.ReadCloser, error) {
	resp, err := c.Request(ctx, http.MethodGet, "/client/v1/runs/"+url.PathEscape(runID)+"/changes", "", nil, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, Decode(resp, nil)
	}
	return resp.Body, nil
}

// CancelRun cancels a run.
func (c *Client) CancelRun(ctx context.Context, runID string) error {
	return c.Do(ctx, http.MethodPost, "/client/v1/runs/"+url.PathEscape(runID)+"/cancel", "", nil, nil)
}

// RunEvent is an event of a run (FTR.NAB.CMN-0001 tech §5).
type RunEvent struct {
	Seq  int
	Type string // started, text_delta, tool_call, tool_result, usage, error, completed, cancelled
	// At is when Nabu stored the event (the SSE field "at"); zero for an old Nabu.
	At   time.Time
	Data json.RawMessage
}

// ReadEvents reads the SSE of a run with the events token until completed;
// it resumes after a broken stream with Last-Event-ID. A refusal of the stream
// (a 4xx, e.g. a rejected events token) is returned as is.
func ReadEvents(ctx context.Context, eventsURL, token string, onEvent func(RunEvent)) error {
	last := 0
	for attempt := 0; ; attempt++ {
		done, err := readEventsOnce(ctx, eventsURL, token, &last, onEvent)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if done {
			return err // nil after "completed"; a refusal of Nabu (4xx) otherwise
		}
		if attempt >= 10 {
			return fmt.Errorf("%w: events: %v", ErrUnavailable, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
}

// StreamEvents reads the events of a run with the token of the client, after
// the event number after, until "completed" or the end of ctx (FTR.HMR.DEV-0004
// R8, R9: the log of a run). A broken stream is read again from the last event;
// onReconnect tells the reader. A run Nabu no longer has is a 404 *APIError.
func (c *Client) StreamEvents(ctx context.Context, runID string, after int, onEvent func(RunEvent), onReconnect func()) error {
	last := after
	for attempt := 0; ; attempt++ {
		tok, err := c.Token(ctx)
		if err != nil {
			return err
		}
		done, err := readEventsOnce(ctx, c.URL+"/client/v1/runs/"+url.PathEscape(runID)+"/events", tok, &last, onEvent)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if done {
			return err
		}
		if attempt >= 5 {
			return fmt.Errorf("%w: events: %v", ErrUnavailable, err)
		}
		if onReconnect != nil {
			onReconnect()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
}

func readEventsOnce(ctx context.Context, eventsURL, token string, last *int, onEvent func(RunEvent)) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, eventsURL, nil)
	if err != nil {
		return true, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	if *last > 0 {
		req.Header.Set("Last-Event-ID", strconv.Itoa(*last))
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode < 500 {
			return true, Decode(resp, nil)
		}
		return false, fmt.Errorf("events %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 8<<20)
	var ev RunEvent
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "id:"):
			ev.Seq, _ = strconv.Atoi(strings.TrimSpace(line[3:]))
		case strings.HasPrefix(line, "event:"):
			ev.Type = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "at:"):
			if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(line[3:])); err == nil {
				ev.At = t
			}
		case strings.HasPrefix(line, "data:"):
			ev.Data = json.RawMessage(strings.TrimSpace(line[5:]))
		case line == "":
			if ev.Type != "" {
				if ev.Seq > *last {
					*last = ev.Seq
				}
				onEvent(ev)
				if ev.Type == "completed" {
					return true, nil
				}
			}
			ev = RunEvent{}
		}
	}
	return false, sc.Err()
}

// Conversation is a conversation of a user in Nabu.
type Conversation struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Title      *string    `json:"title"`
	ArchivedAt *time.Time `json:"archivedAt"`
}

// IsNotFound reports a 404 of Nabu (a conversation that is gone).
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// CreateTopic creates a topic of the user (FTR.HMR.DISC-0001 R2).
func (c *Client) CreateTopic(ctx context.Context, email, title string) (*Conversation, error) {
	var out Conversation
	err := c.Do(ctx, http.MethodPost, "/client/v1/me/conversations", email, map[string]string{"title": title}, &out)
	return &out, err
}

// Conversation reads a conversation of the user.
func (c *Client) Conversation(ctx context.Context, email, id string) (*Conversation, error) {
	var out Conversation
	err := c.Do(ctx, http.MethodGet, "/client/v1/me/conversations/"+url.PathEscape(id), email, nil, &out)
	return &out, err
}

// RenameTopic renames a topic of the user (FTR.HMR.DISC-0001 R3).
func (c *Client) RenameTopic(ctx context.Context, email, id, title string) error {
	return c.Do(ctx, http.MethodPatch, "/client/v1/me/conversations/"+url.PathEscape(id), email, map[string]string{"title": title}, nil)
}

// ArchiveTopic archives a topic of the user (FTR.HMR.DISC-0001 R25).
func (c *Client) ArchiveTopic(ctx context.Context, email, id string) error {
	return c.Do(ctx, http.MethodPatch, "/client/v1/me/conversations/"+url.PathEscape(id), email, map[string]bool{"archived": true}, nil)
}

// PostMessage writes a message of the user to a conversation; out gets the answer of Nabu.
func (c *Client) PostMessage(ctx context.Context, email, id string, in, out any) error {
	return c.Do(ctx, http.MethodPost, "/client/v1/me/conversations/"+url.PathEscape(id)+"/messages", email, in, out)
}

// Notice is a notice of Hammurapi in a topic of a user (FTR.NAB.CHAT-0002 tech §2.1).
type Notice struct {
	Text           string `json:"text"`
	Payload        any    `json:"payload,omitempty"`
	IdempotencyKey string `json:"idempotencyKey"`
}

// PostNotice adds a notice to a topic of the user; a repeat with the same key
// returns the stored one.
func (c *Client) PostNotice(ctx context.Context, email, id string, n Notice) error {
	return c.Do(ctx, http.MethodPost, "/client/v1/me/conversations/"+url.PathEscape(id)+"/notices", email, n, nil)
}
