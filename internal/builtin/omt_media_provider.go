package builtin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const mediaResultTextLimit = 16 << 10

var errMediaResponse = errors.New("The provider did not return a usable result within the media limits. It may have received the request; it was not retried.")

func mediaBaseURL(raw string) bool {
	if !mcpEndpointOK(raw) {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.EscapedPath() == "/v1" && u.RawQuery == "" && !u.ForceQuery
}

func mediaEndpoint(op string) string {
	switch op {
	case mediaImage:
		return "/images/generations"
	case mediaTranscribe:
		return "/audio/transcriptions"
	case mediaSpeech:
		return "/audio/speech"
	default:
		return "/chat/completions"
	}
}

type mediaResult struct {
	text, ext string
	data      []byte
}

type mediaMessage struct {
	Role    string      `json:"role"`
	Content []mediaPart `json:"content"`
}

type mediaImageURL struct {
	URL string `json:"url"`
}

type mediaInputAudio struct {
	Data   []byte `json:"data"`
	Format string `json:"format"`
}

type mediaPart struct {
	Type       string           `json:"type"`
	Text       string           `json:"text,omitempty"`
	ImageURL   *mediaImageURL   `json:"image_url,omitempty"`
	InputAudio *mediaInputAudio `json:"input_audio,omitempty"`
}

type mediaResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
			Audio struct {
				Data       []byte `json:"data"`
				Transcript string `json:"transcript"`
			} `json:"audio"`
		} `json:"message"`
	} `json:"choices"`
	Text *string `json:"text"`
	Data []struct {
		Image []byte `json:"b64_json"`
	} `json:"data"`
}

var mediaHTTP = &http.Client{
	Transport: &http.Transport{
		Protocols: func() *http.Protocols {
			var p http.Protocols
			p.SetHTTP1(true)
			return &p
		}(),
		DialContext:            (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 32 << 10,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (a mediaAccount) request(ctx context.Context, review mediaReview, source []byte, info mediaInfo) (mediaResult, error) {
	model := a.model(review.op)
	var payload any
	switch review.op {
	case mediaVision:
		part := mediaPart{Type: "image_url", ImageURL: &mediaImageURL{
			URL: "data:image/" + info.format + ";base64," + base64.StdEncoding.EncodeToString(source),
		}}
		payload = map[string]any{"model": model, "max_completion_tokens": 1024, "messages": []mediaMessage{{Role: "user", Content: []mediaPart{{Type: "text", Text: review.prompt}, part}}}}
	case mediaImage:
		payload = map[string]any{"model": model, "prompt": review.prompt, "n": 1, "size": "1024x1024", "output_format": "png"}
	case mediaSpeech:
		payload = map[string]any{"model": model, "input": review.prompt, "voice": a.Voice, "response_format": "wav"}
	case mediaVoice:
		part := mediaPart{Type: "input_audio", InputAudio: &mediaInputAudio{Data: source, Format: info.format}}
		payload = map[string]any{
			"model": model, "modalities": []string{"text", "audio"}, "max_completion_tokens": 1024,
			"audio": map[string]string{"voice": a.Voice, "format": "wav"},
			"messages": []mediaMessage{{Role: "user", Content: []mediaPart{part}}},
		}
	case mediaTranscribe:
	default:
		return mediaResult{}, ErrInvalid
	}
	var body io.Reader
	var size int64
	contentType := "application/json"
	if review.op == mediaTranscribe {
		var err error
		body, size, contentType, err = mediaMultipart(model, review.filename, source)
		if err != nil {
			return mediaResult{}, err
		}
	} else {
		data, err := json.Marshal(payload)
		if err != nil {
			return mediaResult{}, errors.New("Could not encode the reviewed media request.")
		}
		body, size = bytes.NewReader(data), int64(len(data))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.BaseURL+mediaEndpoint(review.op), body)
	if err != nil {
		return mediaResult{}, errMediaConfig
	}
	req.GetBody = nil // Never re-send a reviewed request after a transport failure.
	req.ContentLength = size
	req.Header.Set("Content-Type", contentType)
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	resp, err := mediaHTTP.Do(req)
	if err != nil {
		return mediaResult{}, errors.New("The media request did not complete. The provider may have received it; it was not retried.")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mediaResult{}, fmt.Errorf("The media provider returned HTTP %d. No request was retried.", resp.StatusCode)
	}
	if review.op == mediaSpeech {
		if resp.ContentLength > mediaBytes {
			return mediaResult{}, errMediaResponse
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, mediaBytes+1))
		if err != nil {
			return mediaResult{}, errMediaResponse
		}
		return newMediaArtifact("wav", data, "Synthesized speech.")
	}
	var limit int64 = 64 << 10
	if review.op == mediaImage || review.op == mediaVoice {
		limit += int64(base64.StdEncoding.EncodedLen(mediaBytes))
	}
	if resp.ContentLength > limit {
		return mediaResult{}, errMediaResponse
	}
	reader := io.LimitedReader{R: resp.Body, N: limit+1}
	var result mediaResponse
	if err := json.UnmarshalRead(&reader, &result); err != nil || reader.N <= 0 {
		return mediaResult{}, errMediaResponse
	}
	safeText := func(text string) string {
		if a.Token != "" {
			text = strings.ReplaceAll(text, a.Token, "[redacted]")
		}
		shown, truncated := mcpSafeText(strings.TrimSpace(text), mediaResultTextLimit)
		if truncated {
			shown, _ = mcpSafeText(shown, mediaResultTextLimit-len("\n[Text truncated]"))
			shown += "\n[Text truncated]"
		}
		return shown
	}
	switch review.op {
	case mediaImage:
		if len(result.Data) == 1 {
			return newMediaArtifact("png", result.Data[0].Image, "Generated image.")
		}
	case mediaVision:
		if len(result.Choices) == 1 {
			if text := safeText(result.Choices[0].Message.Content); text != "" {
				return mediaResult{text: text}, nil
			}
		}
	case mediaTranscribe:
		if result.Text != nil {
			if text := safeText(*result.Text); text != "" {
				return mediaResult{text: text}, nil
			}
			return mediaResult{text: "No speech was detected."}, nil
		}
	case mediaVoice:
		if len(result.Choices) == 1 {
			audio := result.Choices[0].Message.Audio
			text := safeText(audio.Transcript)
			if text == "" {
				text = "Spoken reply."
			}
			return newMediaArtifact("wav", audio.Data, text)
		}
	}
	return mediaResult{}, errMediaResponse
}

func mediaMultipart(model, filename string, data []byte) (io.Reader, int64, string, error) {
	var header bytes.Buffer
	writer := multipart.NewWriter(&header)
	if err := writer.WriteField("model", model); err != nil {
		return nil, 0, "", err
	}
	if err := writer.WriteField("response_format", "json"); err != nil {
		return nil, 0, "", err
	}
	if _, err := writer.CreateFormFile("file", filename); err != nil {
		return nil, 0, "", err
	}
	split := header.Len()
	if err := writer.Close(); err != nil {
		return nil, 0, "", err
	}
	fields := header.Bytes()
	body := io.MultiReader(bytes.NewReader(fields[:split]), bytes.NewReader(data), bytes.NewReader(fields[split:]))
	return body, int64(len(fields) + len(data)), writer.FormDataContentType(), nil
}

func newMediaArtifact(format string, data []byte, text string) (mediaResult, error) {
	info, err := inspectMedia(data)
	if err != nil || info.format != format {
		return mediaResult{}, errMediaResponse
	}
	if info.image() {
		if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
			return mediaResult{}, errMediaResponse
		}
	}
	return mediaResult{text: text, ext: format, data: data}, nil
}
