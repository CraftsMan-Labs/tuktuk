package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

const (
	deliveryTestSecret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	deliveryTestEvent  = `{"version":1,"event":"case_updated","deliveryId":"case-1","payload":{}}`
)

func TestDeliverCLI(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "deliver" {
		if err := run(args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	t.Run("exact file without credentials", func(t *testing.T) {
		root := newDeliveryCLIHome(t)
		body := "{\r\n  \"payload\": {\"number\": 9007199254740993}, \"deliveryId\": \"case-1\",\n  \"event\": \"case_updated\", \"version\": 1\n}\n"
		body += strings.Repeat(" ", connector.MaxEnvelopeBytes-len(body))
		key, err := hex.DecodeString(deliveryTestSecret)
		if err != nil {
			t.Fatal(err)
		}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := fmt.Sprint(r.Context().Value(http.LocalAddrContextKey))
			if r.Method != http.MethodPost || r.URL.RequestURI() != "/hooks/crm" || r.Host != host || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected delivery request: %s %s host=%q content-type=%q", r.Method, r.URL, r.Host, r.Header.Get("Content-Type"))
			}
			for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Origin", "Referer", "Content-Encoding"} {
				if len(r.Header.Values(name)) != 0 {
					t.Errorf("unexpected %s header", name)
				}
			}
			data, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(data, []byte(body)) {
				t.Errorf("delivery did not preserve the exact file (%d bytes received, %v)", len(data), err)
			}
			timestamp := r.Header.Get("X-TukTuk-Timestamp")
			seconds, err := strconv.ParseInt(timestamp, 10, 64)
			if err != nil || strconv.FormatInt(seconds, 10) != timestamp || time.Since(time.Unix(seconds, 0)).Abs() > 5*time.Minute || len(r.Header.Values("X-TukTuk-Timestamp")) != 1 {
				t.Errorf("invalid timestamp header: %q", timestamp)
			}
			mac := hmac.New(sha256.New, key)
			fmt.Fprintf(mac, "v1\ncrm\n%s\n", timestamp)
			mac.Write(data)
			if r.Header.Get("X-TukTuk-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) || len(r.Header.Values("X-TukTuk-Signature")) != 1 {
				t.Error("invalid signature over exact file")
			}
			fmt.Fprint(w, `{"runId":"exact-run","result":"started"}`)
		}))
		defer endpoint.Close()
		writeDeliveryCLIState(t, root, "address", strings.TrimPrefix(endpoint.URL, "http://"))
		t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
		t.Setenv("NO_PROXY", "")
		if ack := executeDeliverCLI(t, root, writeDeliveryCLIEvent(t, body)); ack != (engine.Delivery{RunID: "exact-run", Result: "started"}) {
			t.Fatalf("unexpected acknowledgement: %+v", ack)
		}
	})

	t.Run("invalid input never sent", func(t *testing.T) {
		root := newDeliveryCLIHome(t)
		var requests atomic.Int32
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer endpoint.Close()
		addr := strings.TrimPrefix(endpoint.URL, "http://")
		writeDeliveryCLIState(t, root, "address", addr)
		check := func(args ...string) {
			t.Helper()
			if err := clientCommand(root, args); err == nil || strings.Contains(err.Error(), deliveryTestSecret) {
				t.Fatalf("expected a safe rejection: %v", err)
			}
		}
		file := writeDeliveryCLIEvent(t, deliveryTestEvent)
		check("deliver", "crm")
		check("deliver", "../crm", file)
		check("deliver", "other", file)
		check("deliver", "crm", t.TempDir()+"/missing.json")
		for _, body := range []string{
			`{"version":1,`,
			strings.Replace(deliveryTestEvent, "case_updated", "wrong_event", 1),
			strings.Replace(deliveryTestEvent, `"payload":{}`, `"payload":[]`, 1),
			deliveryTestEvent + strings.Repeat(" ", connector.MaxEnvelopeBytes-len(deliveryTestEvent)+1),
		} {
			check("deliver", "crm", writeDeliveryCLIEvent(t, body))
		}
		writeDeliveryCLIState(t, root, "address", strings.Replace(addr, "127.0.0.1", "localhost", 1))
		check("deliver", "crm", file)
		writeDeliveryCLIState(t, root, "address", addr)
		if err := root.Chmod("connectors.json", 0644); err != nil {
			t.Fatal(err)
		}
		check("deliver", "crm", file)
		if n := requests.Load(); n != 0 {
			t.Fatalf("invalid inputs made %d HTTP requests", n)
		}
	})

	t.Run("redirects never followed", func(t *testing.T) {
		root := newDeliveryCLIHome(t)
		file := writeDeliveryCLIEvent(t, deliveryTestEvent)
		var followed atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			followed.Add(1)
			fmt.Fprint(w, `{"runId":"unexpected-run","result":"started"}`)
		}))
		defer target.Close()
		for _, status := range []int{http.StatusSeeOther, http.StatusTemporaryRedirect} {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL, status)
			}))
			t.Cleanup(endpoint.Close)
			writeDeliveryCLIState(t, root, "address", strings.TrimPrefix(endpoint.URL, "http://"))
			if err := clientCommand(root, []string{"deliver", "crm", file}); err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) || strings.Contains(err.Error(), target.URL) {
				t.Errorf("redirect %d should fail without exposing its target: %v", status, err)
			}
		}
		const private = "private-synthetic-location"
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/"+private+"%")
			w.WriteHeader(http.StatusTemporaryRedirect)
		}))
		defer endpoint.Close()
		writeDeliveryCLIState(t, root, "address", strings.TrimPrefix(endpoint.URL, "http://"))
		if err := clientCommand(root, []string{"deliver", "crm", file}); err == nil || strings.Contains(err.Error(), private) {
			t.Errorf("invalid redirect should fail without exposing its target: %v", err)
		}
		if n := followed.Load(); n != 0 {
			t.Fatalf("followed %d redirects", n)
		}
	})

	t.Run("acknowledgement scope", func(t *testing.T) {
		root := newDeliveryCLIHome(t)
		writeDeliveryCLIState(t, root, "connectors.json", `{"crm":{"secret":"`+deliveryTestSecret+`","adapter":"generic","event":"case_updated","planId":"cases","callback":{"event":"case_ack","signal":"confirmed","key":"order"}}}`)
		const callback = `{"version":1,"event":"case_ack","deliveryId":"ack-1","parentId":"case-1","payload":{}}`
		const started = `{"runId":"case-run","result":"started"}`
		const delivered = `{"runId":"case-run","result":"delivered"}`
		const duplicate = `{"runId":"case-run","result":"duplicate"}`
		const private = "private-synthetic-state"
		const invalidAck = "invalid delivery acknowledgement"
		for _, tc := range []struct {
			name, event, response, result, failure string
			status                                 int
		}{
			{"start reported delivered", deliveryTestEvent, delivered, "", invalidAck, http.StatusOK},
			{"callback reported started", callback, started, "", invalidAck, http.StatusOK},
			{"callback delivered", callback, delivered, "delivered", "", http.StatusOK},
			{"callback duplicate", callback, duplicate, "duplicate", "", http.StatusOK},
			{"extra state", deliveryTestEvent, `{"runId":"case-run","result":"started","state":"` + private + `"}`, "", invalidAck, http.StatusOK},
			{"receiver error", deliveryTestEvent, private, "", "HTTP 409", http.StatusConflict},
		} {
			t.Run(tc.name, func(t *testing.T) {
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.response)
				}))
				defer endpoint.Close()
				writeDeliveryCLIState(t, root, "address", strings.TrimPrefix(endpoint.URL, "http://"))
				out, stderr, err := deliverCLIProcess(t, root, writeDeliveryCLIEvent(t, tc.event))
				if tc.failure == "" {
					var ack engine.Delivery
					if err != nil || stderr != "" || json.Unmarshal(out, &ack, json.RejectUnknownMembers(true)) != nil ||
						ack != (engine.Delivery{RunID: "case-run", Result: tc.result}) {
						t.Fatalf("unexpected acknowledgement: stdout=%q stderr=%q err=%v", out, stderr, err)
					}
				} else if err == nil || len(out) != 0 || !strings.Contains(stderr, tc.failure) || strings.Contains(stderr, private) {
					t.Fatalf("expected a safe rejection: stdout=%q stderr=%q err=%v", out, stderr, err)
				}
			})
		}
	})

	t.Run("duplicate and conflict", func(t *testing.T) {
		root := newDeliveryCLIHome(t)
		if err := home.Dir(root, "workflows"); err != nil {
			t.Fatal(err)
		}
		writeDeliveryCLIState(t, root, "workflows/cases.json", `{"version":1,"id":"cases","start":"end","steps":[{"id":"end","type":"end"}]}`)
		startCLI(t, root)
		file := writeDeliveryCLIEvent(t, deliveryTestEvent)
		first := executeDeliverCLI(t, root, file)
		retry := executeDeliverCLI(t, root, file)
		if first.Result != "started" || first.RunID == "" || retry.Result != "duplicate" || retry.RunID != first.RunID {
			t.Fatalf("unexpected delivery and retry: %+v, %+v", first, retry)
		}
		const private = "private-synthetic-case"
		changed := strings.Replace(deliveryTestEvent, `"payload":{}`, `"payload":{"case":"`+private+`"}`, 1)
		err := clientCommand(root, []string{"deliver", "crm", writeDeliveryCLIEvent(t, changed)})
		if err == nil || !strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), private) {
			t.Fatalf("expected a safe conflict: %v", err)
		}
	})
}

func newDeliveryCLIHome(t *testing.T) *os.Root {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	writeDeliveryCLIState(t, root, "connectors.json", `{"crm":{"secret":"`+deliveryTestSecret+`","adapter":"generic","event":"case_updated","planId":"cases"}}`)
	return root
}

func writeDeliveryCLIState(t *testing.T, root *os.Root, path, body string) {
	t.Helper()
	if err := home.Atomic(root, path, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func writeDeliveryCLIEvent(t *testing.T, body string) string {
	t.Helper()
	file := t.TempDir() + "/event.json"
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func deliverCLIProcess(t *testing.T, root *os.Root, file string) ([]byte, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDeliverCLI$", "--", "deliver", "crm", file)
	cmd.Env = append(os.Environ(), "TUKTUK_HOME="+root.Name())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, stderr.String(), err
}

func executeDeliverCLI(t *testing.T, root *os.Root, file string) engine.Delivery {
	t.Helper()
	out, stderr, err := deliverCLIProcess(t, root, file)
	if err != nil || stderr != "" {
		t.Fatalf("deliver failed: %v, stderr=%q", err, stderr)
	}
	var ack engine.Delivery
	if err := json.Unmarshal(out, &ack, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("invalid acknowledgement: %v, stdout=%q", err, out)
	}
	return ack
}
