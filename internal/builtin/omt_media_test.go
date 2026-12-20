package builtin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mediaTestHost(t *testing.T) Host {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := Host{Root: root}
	setMediaEnabled(host, true)
	t.Cleanup(func() {
		setMediaEnabled(host, false)
		root.Close()
	})
	if err := root.Mkdir(mediaInputDir, 0700); err != nil {
		t.Fatal(err)
	}
	return host
}

func mediaTestConfig(t *testing.T, host Host, account mediaAccount) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"accounts": map[string]mediaAccount{"test": account}})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Root.WriteFile("omt-media.json", data, 0600); err != nil {
		t.Fatal(err)
	}
}

func mediaTestPage(t *testing.T, host Host, op, key, input string) Page {
	t.Helper()
	page, err := openMedia(t.Context(), host, Request{Op: op, Key: key, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func mediaTestResult(t *testing.T, host Host, id, outcome string) Page {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		page := mediaTestPage(t, host, "media-job", id, "")
		if strings.Contains(page.Text, " — "+outcome+"\n") {
			return page
		}
		if !strings.Contains(page.Text, " — pending\n") || time.Now().After(deadline) {
			t.Fatalf("expected %s: %s", outcome, page.Text)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func mediaTestWAV() []byte {
	return []byte("RIFF\x26\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\xbb\x00\x00\x00\x77\x01\x00\x02\x00\x10\x00data\x02\x00\x00\x00\x00\x00")
}

func TestOMTMediaVoiceReviewReplaysAndKeepsPrivateAudio(t *testing.T) {
	host := mediaTestHost(t)
	const token, model = "fixture-secret", "fixture-voice"
	wav := mediaTestWAV()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var input struct {
			Model    string            `json:"model"`
			Audio    map[string]string `json:"audio"`
			Messages []mediaMessage    `json:"messages"`
		}
		err := json.UnmarshalRead(r.Body, &input)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+token ||
			err != nil || input.Model != model || input.Audio["voice"] != "alloy" || len(input.Messages) != 1 || len(input.Messages[0].Content) != 1 {
			t.Error("voice request did not use the approved target, model, voice and single input turn")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		part := input.Messages[0].Content[0]
		if part.Type != "input_audio" || part.InputAudio == nil || part.InputAudio.Format != "wav" || !bytes.Equal(part.InputAudio.Data, wav) {
			t.Error("provider did not receive the reviewed WAV bytes")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"audio":{"data":%q,"transcript":"Hello\u001b! %s"}}}]}`, base64.StdEncoding.EncodeToString(wav), token)
	}))
	t.Cleanup(server.Close)
	mediaTestConfig(t, host, mediaAccount{BaseURL: server.URL + "/v1", Token: token, VoiceModel: model, Voice: "alloy"})
	if err := host.Root.WriteFile(mediaInputDir+"/clip.wav", wav, 0600); err != nil {
		t.Fatal(err)
	}
	mediaTestPage(t, host, "open", "", "")
	review := mediaTestPage(t, host, "review-media", "test:voice", "clip.wav")
	if calls.Load() != 0 || !strings.Contains(review.Text, server.URL+"/v1/chat/completions") || strings.Contains(review.Text, token) {
		t.Fatalf("review sent data prematurely or failed to show the reviewed destination without the token: %q", review.Text)
	}
	id := review.Actions[0].Key
	mediaTestPage(t, host, "start-media", id, "")
	page := mediaTestResult(t, host, id, "complete")
	if !strings.Contains(page.Text, `Hello\u001b! [redacted]`) || !strings.Contains(page.Text, id+".wav") {
		t.Fatalf("result lacks readable transcript and artifact: %q", page.Text)
	}
	path := mediaJobDir + "/" + id + ".wav"
	stored, err := host.Root.ReadFile(path)
	if err != nil || !bytes.Equal(stored, wav) {
		t.Fatalf("saved artifact does not match the provider audio: %v", err)
	}
	stat, err := host.Root.Stat(path)
	if err != nil || stat.Mode() != 0600 {
		t.Fatalf("artifact is not private: %v %v", stat, err)
	}
	again := mediaTestPage(t, host, "start-media", id, "")
	if !strings.Contains(again.Text, id+".wav") || calls.Load() != 1 {
		t.Fatal("repeating confirmation did not recover the original job without another request")
	}
	removal := mediaTestPage(t, host, "review-remove-media", id, "")
	mediaTestPage(t, host, "remove-media", removal.Actions[0].Key, "")
	if _, err := host.Root.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("removing a job left its audio: %v", err)
	}
}

func TestOMTMediaRejectsChangedAudioAndRevokedReview(t *testing.T) {
	host := mediaTestHost(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	mediaTestConfig(t, host, mediaAccount{BaseURL: server.URL + "/v1", Transcribe: "fixture-transcribe"})
	wav := mediaTestWAV()
	path := mediaInputDir + "/clip.wav"
	if err := host.Root.WriteFile(path, wav, 0600); err != nil {
		t.Fatal(err)
	}
	review := mediaTestPage(t, host, "review-media", "test:transcribe", "clip.wav")
	wav[len(wav)-1] = 1
	if err := host.Root.WriteFile(path, wav, 0600); err != nil {
		t.Fatal(err)
	}
	id := review.Actions[0].Key
	mediaTestPage(t, host, "start-media", id, "")
	page := mediaTestResult(t, host, id, "failed")
	if !strings.Contains(page.Text, errMediaChanged.Error()) {
		t.Fatalf("changed input did not invalidate approval: %q", page.Text)
	}
	review = mediaTestPage(t, host, "review-media", "test:transcribe", "clip.wav")
	setMediaEnabled(host, false)
	setMediaEnabled(host, true)
	if _, err := openMedia(t.Context(), host, Request{Op: "start-media", Key: review.Actions[0].Key}); !errors.Is(err, errMediaReview) {
		t.Fatalf("an approval survived revocation: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("a stale or revoked review sent a recording")
	}
}

func TestOMTMediaRejectsUnstagedFilesAndOversizedImageDimensions(t *testing.T) {
	host := mediaTestHost(t)
	if err := host.Root.WriteFile("outside.wav", mediaTestWAV(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := host.Root.Symlink("../outside.wav", mediaInputDir+"/symlink.wav"); err != nil {
		t.Fatal(err)
	}
	if err := host.Root.Link("outside.wav", mediaInputDir+"/hardlink.wav"); err != nil {
		t.Fatal(err)
	}
	if err := host.Root.WriteFile(mediaInputDir+"/unprivate.wav", mediaTestWAV(), 0644); err != nil {
		t.Fatal(err)
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	data := img.Bytes()
	binary.BigEndian.PutUint32(data[16:20], 9000)
	binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
	if err := host.Root.WriteFile(mediaInputDir+"/large.png", data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../outside.wav", "symlink.wav", "hardlink.wav", "unprivate.wav", "large.png"} {
		if _, err := openMedia(t.Context(), host, Request{Op: "inspect-input", Input: name}); err == nil {
			t.Errorf("unsafe media became visible: %s", name)
		}
	}
}

func TestOMTMediaTranscriptionUploadsExactMultipartAndRejectsRedirect(t *testing.T) {
	wav := mediaTestWAV()
	var redirected atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			redirected.Store(true)
			return
		}
		if r.ContentLength <= int64(len(wav)) || r.ParseMultipartForm(1<<10) != nil {
			t.Error("expected bounded multipart framing with a configured content length")
			http.Error(w, "invalid multipart", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		f, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		defer f.Close()
		if body, err := io.ReadAll(f); err != nil || !bytes.Equal(wav, body) || header.Filename != "clip.wav" || r.FormValue("model") != "approved" {
			t.Error("multipart lost the approved file or model")
		}
		http.Redirect(w, r, "/unapproved", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	account := mediaAccount{BaseURL: server.URL + "/v1", Transcribe: "approved"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := account.request(ctx, mediaReview{op: mediaTranscribe, filename: "clip.wav"}, wav, mediaInfo{format: "wav"})
	if err == nil || !strings.Contains(err.Error(), "307") || redirected.Load() {
		t.Fatalf("provider redirect was not declined: %v", err)
	}
}

func TestOMTMediaInterruptedRecordDoesNotRedispatch(t *testing.T) {
	host := mediaTestHost(t)
	const id = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	job := mediaJob{Account: "past", Operation: mediaImage, Status: "pending", Started: time.Now()}
	if err := saveMediaJob(host.Root, id, job, true); err != nil {
		t.Fatal(err)
	}
	reconnected, err := os.OpenRoot(host.Root.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reconnected.Close() })
	client := Host{Root: reconnected}
	setMediaEnabled(client, true)
	t.Cleanup(func() { setMediaEnabled(client, false) })
	page := mediaTestPage(t, client, "start-media", id, "")
	if !strings.Contains(page.Text, "interrupted") || !strings.Contains(page.Text, "was not retried") {
		t.Fatalf("lost pending work was not marked uncertain: %s", page.Text)
	}
}

func TestOMTMediaCancellationStopsWaitingForProvider(t *testing.T) {
	host := mediaTestHost(t)
	received, released := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		close(received)
		select {
		case <-r.Context().Done():
		case <-released:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(released) })
	mediaTestConfig(t, host, mediaAccount{BaseURL: server.URL + "/v1", Speech: "fixture-speech", Voice: "alloy"})
	review := mediaTestPage(t, host, "review-media", "test:speech", "Sample text")
	id := review.Actions[0].Key
	mediaTestPage(t, host, "start-media", id, "")
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not receive the reviewed request")
	}
	mediaTestPage(t, host, "cancel-media", id, "")
	page := mediaTestResult(t, host, id, "stopped")
	if !strings.Contains(page.Text, "may still charge") {
		t.Fatalf("cancellation treated a request already sent as undone: %s", page.Text)
	}
}

func TestOMTMediaImageGenerationNeverFetchesProviderURLs(t *testing.T) {
	host := mediaTestHost(t)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	var generations, fetches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			fetches.Add(1)
			return
		}
		if generations.Add(1) == 1 {
			fmt.Fprintf(w, `{"data":[{"url":"http://%s/media.png"}]}`, r.Host)
		} else {
			fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(img.Bytes()))
		}
	}))
	t.Cleanup(server.Close)
	mediaTestConfig(t, host, mediaAccount{BaseURL: server.URL + "/v1", Image: "fixture-image"})
	review := mediaTestPage(t, host, "review-media", "test:image", "One image")
	id := review.Actions[0].Key
	mediaTestPage(t, host, "start-media", id, "")
	mediaTestResult(t, host, id, "failed")
	if fetches.Load() != 0 {
		t.Fatal("TukTuk followed a provider-controlled image URL")
	}
	review = mediaTestPage(t, host, "review-media", "test:image", "One image")
	id = review.Actions[0].Key
	mediaTestPage(t, host, "start-media", id, "")
	page := mediaTestResult(t, host, id, "complete")
	data, err := host.Root.ReadFile(mediaJobDir + "/" + id + ".png")
	if err != nil || !bytes.Equal(data, img.Bytes()) || !strings.Contains(page.Text, "Grayscale preview") {
		t.Fatalf("inline PNG did not produce the original image and a preview: %v\n%s", err, page.Text)
	}
}
