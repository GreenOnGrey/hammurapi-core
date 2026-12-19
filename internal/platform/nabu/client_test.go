package nabu

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

// R2: every 5xx of Nabu is ErrUnavailable, even with an error code; 4xx keep their code.
func TestDecode(t *testing.T) {
	if err := Decode(answer(500, `{"error":{"code":"internal","message":"boom"}}`), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("5xx with a code: %v", err)
	}
	var ae *APIError
	if err := Decode(answer(503, ``), nil); !errors.Is(err, ErrUnavailable) || errors.As(err, &ae) {
		t.Fatalf("5xx: %v", err)
	}
	if err := Decode(answer(422, `{"error":{"code":"no_workspace","message":"x"}}`), nil); !errors.As(err, &ae) || ae.Code != "no_workspace" {
		t.Fatalf("4xx: %v", err)
	}
}

// LOG-26: the SSE field "at" of Nabu becomes RunEvent.At; an old Nabu
// without it leaves the time zero.
func TestReadEventsAt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 1\nevent: text_delta\nat: 2026-12-18T07:13:44.123456Z\ndata: {\"delta\":\"a\"}\n\n"+
			"id: 2\nevent: completed\ndata: {\"status\":\"succeeded\"}\n\n")
	}))
	defer srv.Close()
	var got []RunEvent
	last := 0
	done, err := readEventsOnce(t.Context(), srv.URL, "tok", &last, func(e RunEvent) { got = append(got, e) })
	if err != nil || !done || len(got) != 2 {
		t.Fatalf("read events: done=%v err=%v got=%+v", done, err, got)
	}
	want := time.Date(2026, 12, 18, 7, 13, 44, 123456000, time.UTC)
	if !got[0].At.Equal(want) || got[0].Type != "text_delta" || string(got[0].Data) != `{"delta":"a"}` {
		t.Fatalf("event with at: %+v", got[0])
	}
	if !got[1].At.IsZero() {
		t.Fatalf("event without at: %+v", got[1])
	}
}
