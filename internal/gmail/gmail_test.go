package gmail

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

// body encodes s the way the Gmail API delivers message bodies.
func body(s string) *gmailapi.MessagePartBody {
	return &gmailapi.MessagePartBody{Data: base64.URLEncoding.EncodeToString([]byte(s))}
}

func TestParseBody(t *testing.T) {
	tests := []struct {
		name string
		msg  *gmailapi.Message
		want string
	}{
		{
			name: "nil message",
			msg:  nil,
			want: "",
		},
		{
			name: "plain text single part",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/plain",
				Body:     body("Pago Yape S/ 25.00"),
			}},
			want: "Pago Yape S/ 25.00",
		},
		{
			name: "base64url padded body",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/plain",
				Body:     body("Plin recibido"),
			}},
			want: "Plin recibido",
		},
		{
			name: "base64url body without padding",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/plain",
				Body: &gmailapi.MessagePartBody{
					Data: base64.RawURLEncoding.EncodeToString([]byte("Hola")),
				},
			}},
			want: "Hola",
		},
		{
			name: "multipart/mixed with text/plain and attachment",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "multipart/mixed",
				Parts: []*gmailapi.MessagePart{
					{
						MimeType: "text/plain; charset=UTF-8",
						Body:     body("Constancia de pago"),
					},
					{
						MimeType: "application/pdf",
						Filename: "constancia.pdf",
						Body:     &gmailapi.MessagePartBody{AttachmentId: "att-1"},
					},
				},
			}},
			want: "Constancia de pago",
		},
		{
			name: "multipart/alternative prefers text/plain over html",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "multipart/alternative",
				Parts: []*gmailapi.MessagePart{
					{
						MimeType: "text/html",
						Body:     body("<p>HTML version</p>"),
					},
					{
						MimeType: "text/plain",
						Body:     body("plain version"),
					},
				},
			}},
			want: "plain version",
		},
		{
			name: "html fallback strips tags and unescapes entities",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/html",
				Body:     body("<html><body><p>Pago &amp; Yape &lt;ok&gt;</p></body></html>"),
			}},
			want: "Pago & Yape <ok>",
		},
		{
			name: "nested html fallback strips tags",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "multipart/mixed",
				Parts: []*gmailapi.MessagePart{{
					MimeType: "multipart/alternative",
					Parts: []*gmailapi.MessagePart{{
						MimeType: "text/html",
						Body:     body("<div>Yape te envi&#243; S/&nbsp;10</div>"),
					}},
				}},
			}},
			want: "Yape te envi\u00f3 S/\u00a010",
		},
		{
			name: "no matching part",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "application/pdf",
				Body:     &gmailapi.MessagePartBody{AttachmentId: "att-1"},
			}},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseBody(tt.msg); got != tt.want {
				t.Errorf("ParseBody() = %q, want %q", got, tt.want)
			}
		})
	}
}

// gmailMessage builds the JSON body the API returns for users.messages.get with
// format=full.
func gmailMessage(id, payload string) string {
	return fmt.Sprintf(`{
		"id": %q,
		"threadId": "thread-%s",
		"payload": %s,
		"internalDate": "1136214245000"
	}`, id, id, payload)
}

func plainPayload(text string) string {
	return fmt.Sprintf(`{"mimeType": "text/plain", "headers": [
		{"name": "From", "value": "Yape <notificaciones@yape.pe>"},
		{"name": "Subject", "value": "Pago recibido"},
		{"name": "Date", "value": "Mon, 02 Jan 2006 15:04:05 -0700"}
	], "body": {"data": %q}}`, base64.URLEncoding.EncodeToString([]byte(text)))
}

// newFakeGmail serves two list pages and one message per id without any
// network access, and records every request URL it received.
func newFakeGmail(t *testing.T) (*gmailapi.Service, *[]string) {
	t.Helper()

	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.String())

		if strings.HasSuffix(r.URL.Path, "/users/me/messages") {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("pageToken") == "" {
				fmt.Fprint(w, `{"messages": [{"id": "m1", "threadId": "t1"}, {"id": "m2", "threadId": "t2"}], "nextPageToken": "p2"}`)
				return
			}
			fmt.Fprint(w, `{"messages": [{"id": "m3", "threadId": "t3"}]}`)
			return
		}

		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var payload string
		switch id {
		case "m1":
			payload = plainPayload("Pago Yape S/ 25.00")
		case "m2":
			payload = fmt.Sprintf(`{"mimeType": "text/html", "headers": [
				{"name": "From", "value": "BCP <notificaciones@viabcp.com>"},
				{"name": "Subject", "value": "Consumo con tu tarjeta"},
				{"name": "Date", "value": "Tue, 03 Jan 2006 10:00:00 -0500"}
			], "body": {"data": %q}}`,
				base64.URLEncoding.EncodeToString([]byte("<p>Consumo &amp; cargo</p>")))
		default:
			payload = plainPayload("third")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, gmailMessage(id, payload))
	}))
	t.Cleanup(srv.Close)

	svc, err := gmailapi.NewService(context.Background(),
		option.WithEndpoint(srv.URL+"/"),
		option.WithoutAuthentication(),
	)
	if err != nil {
		t.Fatalf("gmailapi.NewService() error = %v, want nil", err)
	}
	return svc, &requests
}

func TestFetchPaginatesAndBuildsMessages(t *testing.T) {
	svc, requests := newFakeGmail(t)
	since := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

	messages, err := Fetch(context.Background(), svc, since, 0)
	if err != nil {
		t.Fatalf("Fetch() error = %v, want nil", err)
	}
	if len(messages) != 3 {
		t.Fatalf("Fetch() returned %d messages, want 3", len(messages))
	}

	// Both list pages carry the same AFTER query; the second page uses the token.
	var listURLs []*url.URL
	for _, raw := range *requests {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse recorded request %q: %v", raw, err)
		}
		if strings.HasSuffix(u.Path, "/users/me/messages") {
			listURLs = append(listURLs, u)
		}
	}
	if len(listURLs) != 2 {
		t.Fatalf("list requests = %d, want 2 (NextPageToken page)", len(listURLs))
	}
	wantQ := fmt.Sprintf("after:%d", since.Unix())
	for i, u := range listURLs {
		if got := u.Query().Get("q"); got != wantQ {
			t.Errorf("list request %d q = %q, want %q", i, got, wantQ)
		}
	}
	if got := listURLs[1].Query().Get("pageToken"); got != "p2" {
		t.Errorf("second page pageToken = %q, want %q", got, "p2")
	}

	wantDate := time.Date(2006, 1, 2, 15, 4, 5, 0, time.FixedZone("", -7*60*60))
	first := messages[0]
	if first.ID != "m1" || first.ThreadID != "thread-m1" {
		t.Errorf("first message ids = (%q, %q), want (%q, %q)", first.ID, first.ThreadID, "m1", "thread-m1")
	}
	if first.From != "Yape <notificaciones@yape.pe>" {
		t.Errorf("first From = %q, want %q", first.From, "Yape <notificaciones@yape.pe>")
	}
	if first.Subject != "Pago recibido" {
		t.Errorf("first Subject = %q, want %q", first.Subject, "Pago recibido")
	}
	if !first.Date.Equal(wantDate) {
		t.Errorf("first Date = %v, want %v", first.Date, wantDate)
	}
	if first.BodyText != "Pago Yape S/ 25.00" {
		t.Errorf("first BodyText = %q, want %q", first.BodyText, "Pago Yape S/ 25.00")
	}

	if got := messages[1].BodyText; got != "Consumo & cargo" {
		t.Errorf("second BodyText = %q, want %q", got, "Consumo & cargo")
	}
}

func TestFetchRespectsMaxResults(t *testing.T) {
	svc, requests := newFakeGmail(t)

	messages, err := Fetch(context.Background(), svc, time.Now().AddDate(0, -2, 0), 2)
	if err != nil {
		t.Fatalf("Fetch() error = %v, want nil", err)
	}
	if len(messages) != 2 {
		t.Fatalf("Fetch() returned %d messages, want 2 (maxResults)", len(messages))
	}
	if got, want := messages[0].ID, "m1"; got != want {
		t.Errorf("first message ID = %q, want %q", got, want)
	}

	for _, raw := range *requests {
		if strings.Contains(raw, "pageToken=") {
			t.Errorf("Fetch() requested another page despite maxResults: %s", raw)
		}
	}
}
