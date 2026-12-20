package builtin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tuktuk/internal/home"
)

var mediaPlugin = Plugin{
	ID: "omt-media", Title: "Media", Permission: "media:private-files,network:approved-accounts",
	Description: "Preview staged images and recordings, or review requests for image analysis and generation, transcription, speech and voice replies.",
	Open:        openMedia,
	SetEnabled:  setMediaEnabled,
}

const (
	mediaInputDir    = "omt-media-inputs"
	mediaJobDir      = "omt-media-artifacts"
	mediaBytes       = 8 << 20
	mediaPromptBytes = 8 << 10
	mediaSpeechBytes = 4 << 10
	mediaMaxJobs     = 24
	mediaBudget      = 2 * time.Minute
)

const mediaHelp = `Media

Stage an image or recording yourself: create omt-media-inputs in the TukTuk home (0700), copy in a PNG, JPEG, WAV or MP3 file (single link, 0600 or 0400), then enter its filename. Max 8 MiB per file; no URLs, subdirectories or device access. Preview does not contact a provider.

For provider actions, create private omt-media.json (0600 or 0400) in the same home. Example (replace the token locally; omit capabilities you do not grant):
{"accounts":{"openai":{"base_url":"https://api.openai.com/v1","token":"YOUR_TOKEN","vision_model":"gpt-4.1-mini","image_model":"gpt-image-1","transcribe_model":"gpt-4o-mini-transcribe","speech_model":"gpt-4o-mini-tts","voice_model":"gpt-audio","voice":"alloy"}}}

The account must implement the OpenAI media endpoints; use a GPT Image model that returns inline PNG for image generation. Only the listed destination and exact models may be used; each send needs review. A voice turn sends one staged WAV or MP3 and returns a spoken reply; no microphone, live session or preceding conversation is included.

Jobs can be reopened from either client. Use Refresh to check progress or Cancel to stop waiting; cancellation cannot undo a request already received. Audio and images are saved as private WAV or PNG files under omt-media-artifacts in the server's TukTuk home; open that file locally for playback or full resolution. Answers and transcripts stay in private job records. Remove old jobs and their output to free one of the 24 slots. No automatic publishing or retries.`

const (
	mediaVision     = "vision"
	mediaImage      = "image"
	mediaTranscribe = "transcribe"
	mediaSpeech     = "speech"
	mediaVoice      = "voice"
)

var mediaOperations = [...]struct{ id, label, prompt string }{
	{mediaVision, "Analyze image", "Enter a staged PNG or JPEG filename, followed by | and your question."},
	{mediaImage, "Generate image", "Describe the PNG image to generate (up to 8 KiB)."},
	{mediaTranscribe, "Transcribe recording", "Enter a staged WAV or MP3 filename."},
	{mediaSpeech, "Synthesize speech", "Enter the text to speak (up to 4 KiB)."},
	{mediaVoice, "Send voice turn", "Enter a staged WAV or MP3 filename for a spoken reply."},
}

func mediaOperationLabel(id string) string {
	for _, op := range mediaOperations {
		if op.id == id {
			return op.label
		}
	}
	return ""
}

var (
	mediaAccountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	mediaModelName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	mediaFilename    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}\.(png|jpe?g|wav|mp3)$`)
	mediaJobID       = regexp.MustCompile(`^[a-z2-7]{26}$`)
	errMediaConfig   = errors.New("Check omt-media.json: use a private, owner-only file with up to eight named accounts and exact approved models.")
	errMediaChanged  = errors.New("The media account or staged file changed. Review the request again.")
	errMediaReview   = errors.New("Media review expired, was already used, or is no longer available. No request was retried.")
	errMediaJob      = errors.New("Media job is no longer available.")
	errMediaStorage  = errors.New("Media storage is unavailable. Check that the media directory is private and owned by the TukTuk user.")
)

type mediaAccount struct {
	BaseURL    string `json:"base_url"`
	Token      string `json:"token,omitempty"`
	Vision     string `json:"vision_model,omitempty"`
	Image      string `json:"image_model,omitempty"`
	Transcribe string `json:"transcribe_model,omitempty"`
	Speech     string `json:"speech_model,omitempty"`
	VoiceModel string `json:"voice_model,omitempty"`
	Voice      string `json:"voice,omitempty"`
}

func (a mediaAccount) model(op string) string {
	switch op {
	case mediaVision:
		return a.Vision
	case mediaImage:
		return a.Image
	case mediaTranscribe:
		return a.Transcribe
	case mediaSpeech:
		return a.Speech
	case mediaVoice:
		return a.VoiceModel
	}
	return ""
}

func (a mediaAccount) digest() [32]byte {
	data, _ := json.Marshal(a)
	return sha256.Sum256(data)
}

func loadMediaAccounts(root *os.Root) (map[string]mediaAccount, error) {
	data, err := home.ReadPrivateConfig(root, "omt-media.json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var cfg struct {
		Accounts map[string]mediaAccount `json:"accounts"`
	}
	if err != nil || json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil || cfg.Accounts == nil || len(cfg.Accounts) > 8 {
		return nil, errMediaConfig
	}
	for name, account := range cfg.Accounts {
		if !mediaAccountName.MatchString(name) || !mediaBaseURL(account.BaseURL) || len(account.Token) > 8192 ||
			account.Token != "" && !mcpBearer.MatchString(account.Token) {
			return nil, errMediaConfig
		}
		var approved bool
		for _, op := range mediaOperations {
			model := account.model(op.id)
			if model != "" {
				if !mediaModelName.MatchString(model) {
					return nil, errMediaConfig
				}
				approved = true
			}
		}
		if !approved || (account.Speech != "" || account.VoiceModel != "") && !mediaAccountName.MatchString(account.Voice) {
			return nil, errMediaConfig
		}
	}
	return cfg.Accounts, nil
}

type mediaReview struct {
	root                          *os.Root
	account, op, filename, prompt string
	configHash, fileHash          [32]byte
	expires                       time.Time
}

type mediaActive struct {
	root   *os.Root
	cancel context.CancelFunc
}

var mediaState = struct {
	sync.Mutex
	enabled map[*os.Root]bool
	reviews map[string]mediaReview
	active  map[string]mediaActive
}{enabled: make(map[*os.Root]bool), reviews: make(map[string]mediaReview), active: make(map[string]mediaActive)}

func setMediaEnabled(host Host, enabled bool) {
	mediaState.Lock()
	defer mediaState.Unlock()
	if enabled {
		mediaState.enabled[host.Root] = true
		return
	}
	delete(mediaState.enabled, host.Root)
	for key, review := range mediaState.reviews {
		if review.root == host.Root {
			delete(mediaState.reviews, key)
		}
	}
	for _, active := range mediaState.active {
		if active.root == host.Root {
			active.cancel()
		}
	}
}

func openMedia(ctx context.Context, host Host, req Request) (Page, error) {
	root := host.Root
	if req.Op != "review-media" && req.Op != "inspect-input" && req.Input != "" {
		return Page{}, ErrInvalid
	}
	switch req.Op {
	case "open", "media-jobs", "inspect-input":
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
	case "start-media", "media-job", "cancel-media", "review-remove-media", "remove-media":
		if !mediaJobID.MatchString(req.Key) {
			return Page{}, ErrInvalid
		}
	case "review-media":
	default:
		return Page{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	switch req.Op {
	case "open":
		page := Page{Text: mediaHelp, Actions: []Action{
			{Label: "Preview staged file", Op: "inspect-input", Prompt: "Enter a staged PNG, JPEG, WAV or MP3 filename."},
			{Label: "Jobs and artifacts", Op: "media-jobs"},
		}}
		accounts, err := loadMediaAccounts(root)
		if err != nil {
			page.Text += "\n\n" + err.Error()
			return page, nil
		}
		names := make([]string, 0, len(accounts))
		for name := range accounts {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			for _, op := range mediaOperations {
				if accounts[name].model(op.id) != "" {
					page.Actions = append(page.Actions, Action{Label: op.label + " — " + name, Op: "review-media", Key: name + ":" + op.id, Prompt: op.prompt})
				}
			}
		}
		return page, nil
	case "inspect-input":
		name := strings.TrimSpace(req.Input)
		data, info, err := readMediaInput(root, name)
		if err != nil {
			return Page{}, err
		}
		preview, err := mediaImagePreview(data, info)
		if err != nil {
			return Page{}, err
		}
		return Page{Text: "Staged file: " + name + "\n" + info.summary(len(data)) + preview, Actions: mediaHomeActions()}, nil
	case "review-media":
		return reviewMedia(root, req.Key, req.Input)
	case "start-media":
		return startMedia(root, req.Key)
	case "media-jobs":
		return listMediaJobs(root)
	case "media-job":
		return showMediaJob(root, req.Key)
	case "cancel-media":
		mediaState.Lock()
		if active := mediaState.active[req.Key]; active.root == root && mediaState.enabled[root] {
			active.cancel()
		}
		mediaState.Unlock()
		return showMediaJob(root, req.Key)
	case "review-remove-media":
		return reviewRemoveMedia(root, req.Key)
	case "remove-media":
		return removeMediaJob(root, req.Key)
	}
	return Page{}, ErrInvalid
}

func mediaHomeActions() []Action {
	return []Action{{Label: "Jobs and artifacts", Op: "media-jobs"}, {Label: "Media home", Op: "open"}}
}

func reviewMedia(root *os.Root, key, input string) (Page, error) {
	name, op, ok := strings.Cut(key, ":")
	if !ok || !mediaAccountName.MatchString(name) || len(input) > mediaPromptBytes || !utf8.ValidString(input) {
		return Page{}, ErrInvalid
	}
	accounts, err := loadMediaAccounts(root)
	if err != nil {
		return Page{}, err
	}
	account := accounts[name]
	model := account.model(op)
	if model == "" {
		return Page{}, errMediaChanged
	}
	review := mediaReview{root: root, account: name, op: op, configHash: account.digest()}
	input = strings.TrimSpace(input)
	switch op {
	case mediaVision:
		review.filename, review.prompt, ok = strings.Cut(input, "|")
		if !ok {
			review.filename, review.prompt, _ = strings.Cut(input, "\n")
		}
		review.filename = strings.TrimSpace(review.filename)
		review.prompt = strings.TrimSpace(review.prompt)
	case mediaTranscribe, mediaVoice:
		review.filename = input
	case mediaImage, mediaSpeech:
		review.prompt = input
	}
	if (op == mediaVision || op == mediaImage || op == mediaSpeech) && review.prompt == "" {
		return Page{}, errors.New("A prompt is required.")
	}
	if op == mediaSpeech && len(review.prompt) > mediaSpeechBytes {
		return Page{}, errors.New("Speech text must fit within 4 KiB.")
	}
	if account.Token != "" && strings.Contains(review.prompt, account.Token) {
		return Page{}, errors.New("Do not include provider credentials in media prompts.")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s\nAccount: %s\nDestination: %s\nModel: %s\n", mediaOperationLabel(op), name, account.BaseURL+mediaEndpoint(op), model)
	if op == mediaSpeech || op == mediaVoice {
		fmt.Fprintf(&text, "Voice: %s\n", account.Voice)
	}
	if op == mediaVision || op == mediaTranscribe || op == mediaVoice {
		data, info, err := readMediaInput(root, review.filename)
		if err != nil {
			return Page{}, err
		}
		if info.image() != (op == mediaVision) {
			return Page{}, errors.New("This operation requires the supported image or audio format shown in the prompt.")
		}
		review.fileHash = sha256.Sum256(data)
		fmt.Fprintf(&text, "Staged file: %s — %s\n", review.filename, info.summary(len(data)))
		preview, err := mediaImagePreview(data, info)
		if err != nil {
			return Page{}, err
		}
		text.WriteString(preview)
	}
	if review.prompt != "" {
		shown, _ := mcpSafeText(review.prompt, mediaPromptBytes*6)
		fmt.Fprintf(&text, "\nText to send:\n%s\n", shown)
	}
	id, err := rememberMediaReview(review)
	if err != nil {
		return Page{}, err
	}
	return Page{Text: text.String(), Actions: []Action{{Label: "Send to " + name, Op: "start-media", Key: id,
		Confirm: "Send the exact reviewed media or text to " + name + " using " + model + "? The request may be billable."}}}, nil
}

func rememberMediaReview(review mediaReview) (string, error) {
	mediaState.Lock()
	defer mediaState.Unlock()
	if !mediaState.enabled[review.root] {
		return "", ErrDisabled
	}
	now := time.Now()
	for id, entry := range mediaState.reviews {
		if !now.Before(entry.expires) {
			delete(mediaState.reviews, id)
		}
	}
	if len(mediaState.reviews) >= 64 {
		return "", errors.New("Too many pending media reviews. Wait for one to expire (three minutes).")
	}
	id := strings.ToLower(rand.Text())
	review.expires = now.Add(3 * time.Minute)
	mediaState.reviews[id] = review
	return id, nil
}

func startMedia(root *os.Root, id string) (Page, error) {
	mediaState.Lock()
	if !mediaState.enabled[root] {
		mediaState.Unlock()
		return Page{}, ErrDisabled
	}
	review := mediaState.reviews[id]
	if review.root != root || review.op == "remove" || !time.Now().Before(review.expires) {
		mediaState.Unlock()
		page, err := showMediaJob(root, id)
		if errors.Is(err, errMediaJob) {
			err = errMediaReview
		}
		return page, err
	}
	if len(mediaState.active) >= 4 {
		mediaState.Unlock()
		return Page{}, errors.New("Four media jobs are already running. Refresh or cancel one before starting another.")
	}
	jobs, err := scanMediaJobs(root)
	if err != nil || len(jobs) >= mediaMaxJobs {
		mediaState.Unlock()
		if err != nil {
			return Page{}, err
		}
		return Page{}, errors.New("Media storage has 24 jobs. Remove a finished job or artifact before starting another.")
	}
	job := mediaJob{Account: review.account, Operation: review.op, Status: "pending", Started: time.Now().UTC()}
	if err := saveMediaJob(root, id, job, true); err != nil {
		mediaState.Unlock()
		return Page{}, err
	}
	delete(mediaState.reviews, id)
	ctx, cancel := context.WithTimeout(context.Background(), mediaBudget)
	mediaState.active[id] = mediaActive{root: root, cancel: cancel}
	mediaState.Unlock()
	go runMediaJob(ctx, cancel, id, review, job)
	return showMediaJob(root, id)
}

func runMediaJob(ctx context.Context, cancel context.CancelFunc, id string, review mediaReview, job mediaJob) {
	defer cancel()
	result, err := performMediaReview(ctx, review)
	mediaState.Lock()
	defer mediaState.Unlock()
	defer delete(mediaState.active, id)
	root := review.root
	switch {
	case ctx.Err() != nil:
		job.Status, job.Text = "stopped", "Timed out or cancelled. If the provider received the request it may still charge or complete it. No request was retried."
	case err != nil:
		job.Status, job.Text = "failed", err.Error()
	default:
		job.Status, job.Text = "complete", result.text
		if len(result.data) != 0 {
			if err := saveMediaArtifact(root, id, result); err != nil {
				job.Status, job.Text = "failed", "The provider responded, but TukTuk could not save the artifact. No request was retried."
			} else {
				job.Artifact = result.ext
			}
		}
	}
	// If the home became unavailable the durable pending record remains and
	// is shown as interrupted on the next inspection; never retry a send.
	_ = saveMediaJob(root, id, job, false)
}

func performMediaReview(ctx context.Context, review mediaReview) (mediaResult, error) {
	if err := ctx.Err(); err != nil {
		return mediaResult{}, err
	}
	var data []byte
	var info mediaInfo
	if review.filename != "" {
		var err error
		data, info, err = readMediaInput(review.root, review.filename)
		if err != nil || sha256.Sum256(data) != review.fileHash {
			return mediaResult{}, errMediaChanged
		}
	}
	accounts, err := loadMediaAccounts(review.root)
	if err != nil {
		return mediaResult{}, errMediaChanged
	}
	account, ok := accounts[review.account]
	if !ok || account.digest() != review.configHash {
		return mediaResult{}, errMediaChanged
	}
	if err := ctx.Err(); err != nil {
		return mediaResult{}, err
	}
	return account.request(ctx, review, data, info)
}
