// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// writeCatalogue is the test catalogue with one write of each shape the dispatcher sends (#951).
func writeCatalogue() catalogue.Catalogue {
	c := testCatalogue()
	id := []catalogue.Input{{Name: "id", In: "path", Type: "string", Required: true}}
	ok := catalogue.Response{Status: 200, MediaType: "application/json", Schema: json.RawMessage(`{}`)}
	empty := catalogue.Response{Status: 204, Schema: json.RawMessage(`{}`)}
	cred := []string{catalogue.CredentialAPIToken}
	c.Operations = append(c.Operations,
		catalogue.Operation{
			Key: "post-api-v2-gadgets", Method: "POST", Path: "/api/v2/gadgets", Inputs: []catalogue.Input{},
			Response: ok, Pagination: []string{}, Credentials: cred, Effect: catalogue.EffectWrite,
			Request: &catalogue.Request{MediaType: "application/vnd.api+json", Fields: []catalogue.Field{
				{Flag: "shred", Pointer: "/data/attributes/shred", Type: "boolean", DestructiveWhen: json.RawMessage("true")},
			}},
		},
		catalogue.Operation{
			Key: "post-api-v2-gadgets-id-actions-polish", Method: "POST", Path: "/api/v2/gadgets/{id}/actions/polish", Inputs: id,
			Response: ok, Pagination: []string{}, Credentials: cred, Effect: catalogue.EffectWrite, Request: &catalogue.Request{},
		},
		catalogue.Operation{
			Key: "delete-api-v2-gadgets-id", Method: "DELETE", Path: "/api/v2/gadgets/{id}", Inputs: id,
			Response: empty, Pagination: []string{}, Credentials: cred, Effect: catalogue.EffectDestructive, Request: &catalogue.Request{},
		},
		catalogue.Operation{
			Key: "put-api-v2-uploads-id", Method: "PUT", Path: "/api/v2/uploads/{id}", Inputs: id,
			Response: ok, Pagination: []string{}, Credentials: cred, Effect: catalogue.EffectWrite,
			Request: &catalogue.Request{MediaType: "application/octet-stream"},
		},
		catalogue.Operation{
			Key: "post-api-v2-forms", Method: "POST", Path: "/api/v2/forms", Inputs: []catalogue.Input{},
			Response: ok, Pagination: []string{}, Credentials: cred, Effect: catalogue.EffectWrite,
			Request: &catalogue.Request{MediaType: "multipart/form-data"},
		},
		catalogue.Operation{
			Key: "post-api-v2-purges", Method: "POST", Path: "/api/v2/purges", Inputs: []catalogue.Input{},
			Response: ok, Pagination: []string{}, Credentials: cred, Effect: "purge", Request: &catalogue.Request{},
		},
	)
	return c
}

func writeClient(t *testing.T, origin string, allow bool) *Client {
	t.Helper()
	c, err := New(Config{Origin: origin, Token: testToken, CacheDir: t.TempDir(), AllowWrites: allow})
	if err != nil {
		t.Fatal(err)
	}
	c.cat = writeCatalogue()
	return c
}

func generatedCatalogue(t *testing.T) catalogue.Catalogue {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "docs", "api-reference", "catalogue.json"))
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalogue.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// AC-05: a client that did not opt in sends no write of the generated catalogue.
func TestWritesNeedTheOptIn(t *testing.T) {
	api := newRecorder(t, okJSON)
	c, err := New(Config{Origin: api.srv.URL, Token: testToken, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	c.cat = generatedCatalogue(t)
	writes := 0
	for _, op := range c.cat.Operations {
		if op.Effect == catalogue.EffectRead {
			continue
		}
		writes++
		in := Inputs{}
		for _, input := range op.Inputs {
			if input.In == "path" {
				in[input.Name] = "x"
			}
		}
		_, err := c.Send(context.Background(), op.Key, in, []byte(`{}`), SendOptions{Confirmed: true})
		if !errors.Is(err, ErrWritesNotAllowed) {
			t.Errorf("%s: err = %v, want ErrWritesNotAllowed", op.Key, err)
		}
	}
	if writes == 0 {
		t.Fatal("the generated catalogue holds no write")
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent without the opt-in", n)
	}
}

// AC-05: a client with no token sends nothing at all.
func TestNoTokenSendsNothing(t *testing.T) {
	api := newRecorder(t, okJSON)
	c, err := New(Config{Origin: api.srv.URL, CacheDir: t.TempDir(), AllowWrites: true})
	if err != nil {
		t.Fatalf("New without a token: %v", err)
	}
	c.cat = writeCatalogue()
	if _, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{}); !errors.Is(err, ErrNoToken) {
		t.Errorf("read: err = %v, want ErrNoToken", err)
	}
	if _, err := c.Send(context.Background(), "post-api-v2-gadgets-id-actions-polish", Inputs{"id": "g-1"}, nil, SendOptions{}); !errors.Is(err, ErrNoToken) {
		t.Errorf("write: err = %v, want ErrNoToken", err)
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent without a token", n)
	}
}

// AC-05: each refusal happens before any I/O.
func TestSendRefusesBeforeAnyRequest(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := writeClient(t, api.srv.URL, true)
	cases := []struct {
		name string
		key  string
		in   Inputs
		body []byte
		opts SendOptions
		want error
	}{
		{"destructive without confirmation", "delete-api-v2-gadgets-id", Inputs{"id": "g-1"}, nil, SendOptions{}, ErrNotConfirmed},
		{"a read through Send", "get-api-v2-account-details", Inputs{}, nil, SendOptions{}, ErrUseDo},
		{"unknown effect", "post-api-v2-purges", Inputs{}, nil, SendOptions{Confirmed: true}, ErrUnknownEffect},
		{"body where none is taken", "post-api-v2-gadgets-id-actions-polish", Inputs{"id": "g-1"}, []byte(`{}`), SendOptions{}, ErrBodyNotTaken},
		{"missing body", "post-api-v2-gadgets", Inputs{}, nil, SendOptions{}, ErrBodyRequired},
		{"unparseable JSON", "post-api-v2-gadgets", Inputs{}, []byte(`{"data":`), SendOptions{}, ErrBodyNotJSON},
		{"unsupported media type", "post-api-v2-forms", Inputs{}, []byte(`x`), SendOptions{}, ErrMediaType},
		{"unknown key", "post-api-v2-nothing", Inputs{}, nil, SendOptions{}, ErrNotOffered},
		{"slash in a parameter", "post-api-v2-gadgets-id-actions-polish", Inputs{"id": "a/../b"}, nil, SendOptions{}, ErrBadPathParameter},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.Send(context.Background(), tc.key, tc.in, tc.body, tc.opts)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := c.Do(context.Background(), "post-api-v2-gadgets", Inputs{}); !errors.Is(err, ErrNotARead) {
		t.Errorf("a write through Do: err = %v, want ErrNotARead", err)
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent; every refusal must happen before I/O", n)
	}
}

// AC-05: confinement, origin pinning, no redirects and the token-last rule hold for writes.
func TestSendKeepsTheReadGuards(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := writeClient(t, api.srv.URL, true)
	c.mutateURL = func(u *url.URL) { u.Path = "/api/v2/admin/users"; u.RawPath = "" }
	if _, err := c.Send(context.Background(), "post-api-v2-gadgets-id-actions-polish", Inputs{"id": "g-1"}, nil, SendOptions{}); !errors.Is(err, ErrConfinement) {
		t.Errorf("tampered path: err = %v, want ErrConfinement", err)
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent past the final check", n)
	}

	elsewhere := newRecorder(t, okJSON)
	redirecting := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+r.URL.Path, http.StatusTemporaryRedirect) //nolint:gosec // the test redirects on purpose
	})
	c = writeClient(t, redirecting.srv.URL, true)
	if _, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, []byte(`{"data":{}}`), SendOptions{}); !errors.Is(err, ErrRedirect) {
		t.Errorf("redirect: err = %v, want ErrRedirect", err)
	}
	if elsewhere.count() != 0 {
		t.Error("the write followed the redirect")
	}

	echo := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.api+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		echoed := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		_, _ = w.Write([]byte(`{"errors":[{"status":"422","title":"bad","detail":"` + echoed + `"}]}`)) //nolint:gosec // the test echoes the token on purpose, to prove the client scrubs it
	})
	c = writeClient(t, echo.srv.URL, true)
	_, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, []byte(`{"data":{}}`), SendOptions{})
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("err = %v; the token must be scrubbed", err)
	}
}

// AC-05: a write carries its media type and body, and the token only on the wire.
func TestSendSendsTheWrite(t *testing.T) {
	var gotBody []byte
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	})
	c := writeClient(t, api.srv.URL, true)
	resp, err := c.Send(context.Background(), "delete-api-v2-gadgets-id", Inputs{"id": "g-1"}, nil, SendOptions{Confirmed: true})
	if err != nil || resp.Status != http.StatusNoContent {
		t.Fatalf("delete: %v %+v", err, resp)
	}
	if r := api.last(); r.Method != http.MethodDelete || r.URL.Path != "/api/v2/gadgets/g-1" || r.Header.Get("Authorization") != "Bearer "+testToken {
		t.Errorf("request %s %s auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	}

	body := []byte(`{"data":{"type":"gadgets"}}`)
	if _, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, body, SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := api.last(); r.Header.Get("Content-Type") != "application/vnd.api+json" || string(gotBody) != string(body) {
		t.Errorf("content type %q body %s", r.Header.Get("Content-Type"), gotBody)
	}
	if _, err := c.Send(context.Background(), "put-api-v2-uploads-id", Inputs{"id": "u-1"}, []byte{0x1f, 0x8b, 0}, SendOptions{}); err != nil {
		t.Fatalf("binary upload: %v", err)
	}
	if api.last().Header.Get("Content-Type") != "application/octet-stream" {
		t.Error("the binary upload lost its media type")
	}
}

// AC-05, AC-09: Prepare describes the exact request and sends nothing; it holds no token.
func TestPrepareSendsNothing(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := writeClient(t, api.srv.URL, true)
	body := []byte(`{"data":{"type":"gadgets"}}`)
	req, err := c.Prepare("post-api-v2-gadgets", Inputs{}, body)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPost || req.URL != api.srv.URL+"/api/v2/gadgets" || string(req.Body) != string(body) ||
		req.Header.Get("Content-Type") != "application/vnd.api+json" || req.Header.Get("Authorization") != "" {
		t.Errorf("prepared %+v", req)
	}
	if _, err := c.Prepare("delete-api-v2-gadgets-id", Inputs{"id": "g-1"}, nil); err != nil {
		t.Errorf("a destructive call is prepared without confirmation: %v", err)
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent by Prepare", n)
	}
}

// AC-05: TokenFunc supplies the token per request.
func TestTokenFunc(t *testing.T) {
	api := newRecorder(t, okJSON)
	calls := 0
	c, err := New(Config{Origin: api.srv.URL, CacheDir: t.TempDir(), TokenFunc: func(context.Context) (string, error) {
		calls++
		return "tfe-supplied-" + strconv.Itoa(calls), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.cat = writeCatalogue()
	for range 2 {
		if _, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || api.last().Header.Get("Authorization") != "Bearer tfe-supplied-2" {
		t.Errorf("calls %d, last auth %q", calls, api.last().Header.Get("Authorization"))
	}
}

// AC-05: the opt-in holds for every write shape of the test catalogue, without the generated one.
func TestWritesNeedTheOptInOnEveryShape(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := writeClient(t, api.srv.URL, false)
	for _, op := range c.cat.Operations {
		if op.Effect == catalogue.EffectRead {
			continue
		}
		_, err := c.Send(context.Background(), op.Key, Inputs{"id": "x"}, []byte(`{}`), SendOptions{Confirmed: true})
		if !errors.Is(err, ErrWritesNotAllowed) {
			t.Errorf("%s: err = %v, want ErrWritesNotAllowed", op.Key, err)
		}
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent without the opt-in", n)
	}
}

// AC-17: a write whose body holds a destructive-when value needs the confirmation a destructive
// operation needs, and other bodies of the same write do not.
func TestConditionallyDestructiveBody(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := writeClient(t, api.srv.URL, true)
	send := func(body string, opts SendOptions) error {
		_, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, []byte(body), opts)
		return err
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"canonical members", `{"data":{"attributes":{"shred":true}}}`},
		{"case-insensitive members", `{"Data":{"Attributes":{"Shred":true}}}`},
		{"repeated attributes", `{"data":{"attributes":{"shred":true},"attributes":{}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := api.count()
			if err := send(tc.body, SendOptions{}); !errors.Is(err, ErrNotConfirmed) {
				t.Errorf("sending without confirmation: got %v, want ErrNotConfirmed", err)
			}
			if sent := api.count() - before; sent != 0 {
				t.Errorf("sent %d requests before confirmation", sent)
			}
		})
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent before confirmation", n)
	}
	for _, body := range []string{`{"data":{"attributes":{"shred":false}}}`, `{"data":{"attributes":{}}}`} {
		if err := send(body, SendOptions{}); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
	if err := send(`{"data":{"attributes":{"shred":true}}}`, SendOptions{Confirmed: true}); err != nil {
		t.Errorf("confirmed: %v", err)
	}
	if n := api.count(); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
	op, _ := c.Catalogue().Operation("post-api-v2-gadgets")
	if !DestructiveBody(op, []byte(`{"data":{"attributes":{"shred":true}}}`)) || DestructiveBody(op, []byte(`{"data":{"attributes":{"shred":false}}}`)) {
		t.Error("DestructiveBody does not report the condition")
	}
}
