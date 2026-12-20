package builtin

import (
	"bytes"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"tuktuk/internal/home"
)

var errMediaFormat = errors.New("Unsupported or incomplete media. Use a matching PNG, JPEG, WAV or MP3 file no larger than 8 MiB; images may have up to 8 megapixels.")

type mediaInfo struct {
	format        string
	width, height int
}

func (m mediaInfo) image() bool { return m.width != 0 }

func (m mediaInfo) summary(size int) string {
	if m.image() {
		return fmt.Sprintf("%s, %d × %d, %d bytes", strings.ToUpper(m.format), m.width, m.height, size)
	}
	return fmt.Sprintf("%s audio, %d bytes", strings.ToUpper(m.format), size)
}

func readMediaInput(root *os.Root, name string) ([]byte, mediaInfo, error) {
	if !mediaFilename.MatchString(name) {
		return nil, mediaInfo{}, errors.New("Enter a staged filename with a .png, .jpg, .jpeg, .wav or .mp3 extension, not a path or URL.")
	}
	dir, err := openMediaDir(root, mediaInputDir, false)
	if err != nil {
		return nil, mediaInfo{}, errors.New("Staged file unavailable. Use the private omt-media-inputs directory described on the Media home page.")
	}
	defer dir.Close()
	data, err := readMediaPrivate(dir, name, mediaBytes)
	if err != nil {
		return nil, mediaInfo{}, errors.New("Staged file unavailable or over 8 MiB. Use a private regular file owned by the TukTuk owner, with one link and mode 0600 or 0400.")
	}
	info, err := inspectMedia(data)
	if err != nil || !(strings.HasSuffix(name, "."+info.format) || info.format == "jpeg" && strings.HasSuffix(name, ".jpg")) {
		return nil, mediaInfo{}, errMediaFormat
	}
	return data, info, nil
}

func inspectMedia(data []byte) (mediaInfo, error) {
	if len(data) == 0 || len(data) > mediaBytes {
		return mediaInfo{}, errMediaFormat
	}
	if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) || bytes.HasPrefix(data, []byte("\xff\xd8")) {
		config, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 4096 || config.Height > 4096 || config.Width*config.Height > 8<<20 {
			return mediaInfo{}, errMediaFormat
		}
		return mediaInfo{format: format, width: config.Width, height: config.Height}, nil
	}
	if validMediaWAV(data) {
		return mediaInfo{format: "wav"}, nil
	}
	if validMediaMP3(data) {
		return mediaInfo{format: "mp3"}, nil
	}
	return mediaInfo{}, errMediaFormat
}

func validMediaWAV(data []byte) bool {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" || uint64(binary.LittleEndian.Uint32(data[4:8])) != uint64(len(data)-8) {
		return false
	}
	var format, samples bool
	for chunks := data[12:]; len(chunks) > 0; {
		if len(chunks) < 8 {
			return false
		}
		size := uint64(binary.LittleEndian.Uint32(chunks[4:8]))
		span := 8 + size + size%2
		if span > uint64(len(chunks)) {
			return false
		}
		switch string(chunks[:4]) {
		case "fmt ":
			if format || size < 16 || binary.LittleEndian.Uint16(chunks[10:12]) == 0 || binary.LittleEndian.Uint32(chunks[12:16]) == 0 {
				return false
			}
			format = true
		case "data":
			if !format || samples || size == 0 {
				return false
			}
			samples = true
		}
		chunks = chunks[span:]
	}
	return format && samples
}

func validMediaMP3(data []byte) bool {
	if bytes.HasPrefix(data, []byte("ID3")) {
		if len(data) < 10 || data[3] < 2 || data[3] > 4 || (data[6]|data[7]|data[8]|data[9])&0x80 != 0 {
			return false
		}
		size := 10 + (int(data[6])<<21 | int(data[7])<<14 | int(data[8])<<7 | int(data[9]))
		if data[3] == 4 && data[5]&0x10 != 0 {
			size += 10
		}
		if size > len(data) {
			return false
		}
		data = data[size:]
	}
	if len(data) < 4 || data[0] != 0xff || data[1]&0xe0 != 0xe0 || data[1]&0x06 != 0x02 || data[2]&0x0c == 0x0c {
		return false
	}
	version, rate, frequency := (data[1]>>3)&3, data[2]>>4, (data[2]>>2)&3
	if version == 1 || rate == 0 || rate == 15 {
		return false
	}
	sampleRate := [...]int{44100, 48000, 32000}[frequency]
	bitRate := [...]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}[rate]
	scale := 144000
	if version != 3 {
		bitRate = [...]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}[rate]
		sampleRate /= 2
		if version == 0 {
			sampleRate /= 2
		}
		scale /= 2
	}
	return len(data) >= scale*bitRate/sampleRate+int((data[2]>>1)&1)
}

func mediaImagePreview(data []byte, info mediaInfo) (string, error) {
	if !info.image() {
		return "", nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", errMediaFormat
	}
	const shades = " .:-=+*#%@"
	w := min(40, info.width)
	h := max(1, min(16, (w*info.height+info.width)/(2*info.width)))
	w = max(1, min(w, (2*h*info.width+info.height-1)/info.height))
	var text strings.Builder
	text.WriteString("\n\nGrayscale preview:\n")
	bounds := img.Bounds()
	for y := range h {
		for x := range w {
			c := color.GrayModel.Convert(img.At(bounds.Min.X+x*info.width/w, bounds.Min.Y+y*info.height/h)).(color.Gray)
			text.WriteByte(shades[int(c.Y)*(len(shades)-1)/255])
		}
		text.WriteByte('\n')
	}
	return text.String(), nil
}

func openMediaDir(root *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := home.Dir(root, name); err != nil {
			return nil, errMediaStorage
		}
	}
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fs.ErrNotExist
	}
	private := func(info fs.FileInfo) bool {
		return info.Mode() == fs.ModeDir|0700 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
	}
	if err != nil || !private(info) {
		return nil, errMediaStorage
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil, errMediaStorage
	}
	info, err = dir.Stat(".")
	if err != nil || !private(info) {
		dir.Close()
		return nil, errMediaStorage
	}
	return dir, nil
}

func openMediaPrivate(dir *os.Root, name string, limit int64) (*os.File, int64, error) {
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if (info.Mode() != 0600 && info.Mode() != 0400) || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || info.Size() > limit {
		f.Close()
		return nil, 0, errMediaStorage
	}
	return f, info.Size(), nil
}

func readMediaPrivate(dir *os.Root, name string, limit int64) ([]byte, error) {
	f, _, err := openMediaPrivate(dir, name, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errMediaStorage
	}
	return data, err
}

func mediaArtifactSummary(dir *os.Root, name, format string) (string, error) {
	if format == "wav" {
		f, size, err := openMediaPrivate(dir, name, mediaBytes)
		if err != nil {
			return "", err
		}
		defer f.Close()
		var header [12]byte
		if _, err := io.ReadFull(f, header[:]); err != nil || string(header[:4]) != "RIFF" ||
			string(header[8:]) != "WAVE" || int64(binary.LittleEndian.Uint32(header[4:8])) != size-8 {
			return "", errMediaFormat
		}
		return (mediaInfo{format: format}).summary(int(size)), nil
	}
	data, err := readMediaPrivate(dir, name, mediaBytes)
	if err != nil {
		return "", err
	}
	info, err := inspectMedia(data)
	if err != nil || info.format != format {
		return "", errMediaFormat
	}
	preview, err := mediaImagePreview(data, info)
	if err != nil {
		return "", err
	}
	return info.summary(len(data)) + preview, nil
}

type mediaJob struct {
	Account   string    `json:"account"`
	Operation string    `json:"operation"`
	Status    string    `json:"status"`
	Started   time.Time `json:"started"`
	Text      string    `json:"text,omitempty"`
	Artifact  string    `json:"artifact,omitempty"`
}

func readMediaJob(dir *os.Root, id string) (mediaJob, error) {
	var job mediaJob
	data, err := readMediaPrivate(dir, id+".json", 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return job, errMediaJob
	}
	if err != nil || json.Unmarshal(data, &job) != nil || !mediaAccountName.MatchString(job.Account) ||
		mediaOperationLabel(job.Operation) == "" ||
		(job.Artifact != "" && job.Artifact != "wav" && job.Artifact != "png") {
		return mediaJob{}, errMediaStorage
	}
	switch job.Status {
	case "pending", "complete", "stopped", "failed":
		return job, nil
	default:
		return mediaJob{}, errMediaStorage
	}
}

func saveMediaJob(root *os.Root, id string, job mediaJob, create bool) error {
	dir, err := openMediaDir(root, mediaJobDir, create)
	if err != nil {
		return errMediaStorage
	}
	defer dir.Close()
	data, err := json.Marshal(job)
	if err == nil {
		if create {
			err = home.Create(dir, id+".json", data)
		} else {
			err = home.Atomic(dir, id+".json", data)
		}
	}
	if err != nil {
		return errMediaStorage
	}
	return nil
}

func saveMediaArtifact(root *os.Root, id string, result mediaResult) error {
	dir, err := openMediaDir(root, mediaJobDir, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	return home.Create(dir, id+"."+result.ext, result.data)
}

type mediaJobEntry struct {
	id string
	job mediaJob
}

// Caller holds mediaState so concurrent confirmations cannot both reserve the
// last slot. A pending manifest survives a server exit or lost client reply.
func scanMediaJobs(root *os.Root) ([]mediaJobEntry, error) {
	dir, err := openMediaDir(root, mediaJobDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		return nil, errMediaStorage
	}
	defer f.Close()
	const limit = 2*mediaMaxJobs + 8
	names, err := f.Readdirnames(limit+1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(names) > limit {
		return nil, errMediaStorage
	}
	var jobs []mediaJobEntry
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !mediaJobID.MatchString(id) {
			continue
		}
		job, err := readMediaJob(dir, id)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, mediaJobEntry{id, job})
	}
	return jobs, nil
}

func getMediaJob(root *os.Root, id string) (mediaJob, error) {
	dir, err := openMediaDir(root, mediaJobDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return mediaJob{}, errMediaJob
	}
	if err != nil {
		return mediaJob{}, err
	}
	defer dir.Close()
	return readMediaJob(dir, id)
}

func listMediaJobs(root *os.Root) (Page, error) {
	mediaState.Lock()
	jobs, err := scanMediaJobs(root)
	for i := range jobs {
		if jobs[i].job.Status == "pending" && mediaState.active[jobs[i].id].root != root {
			jobs[i].job.Status = "interrupted"
		}
	}
	mediaState.Unlock()
	if err != nil {
		return Page{}, err
	}
	slices.SortFunc(jobs, func(a, b mediaJobEntry) int { return b.job.Started.Compare(a.job.Started) })
	page := Page{Text: fmt.Sprintf("Media jobs and artifacts (%d/%d)\nSelect a job to check status, inspect a result, or remove it.", len(jobs), mediaMaxJobs), Actions: mediaHomeActions()}
	for _, entry := range jobs {
		job := entry.job
		label := fmt.Sprintf("%s / %s — %s — %s", job.Account, job.Operation, job.Status, job.Started.Local().Format("Jan 2 15:04:05"))
		page.Actions = append(page.Actions, Action{Label: label, Op: "media-job", Key: entry.id})
	}
	return page, nil
}

func showMediaJob(root *os.Root, id string) (Page, error) {
	mediaState.Lock()
	job, err := getMediaJob(root, id)
	active := mediaState.active[id].root == root
	mediaState.Unlock()
	if err != nil {
		return Page{}, err
	}
	page := Page{Actions: mediaHomeActions()}
	if job.Status == "pending" {
		if active {
			job.Text = "The reviewed request is running. Refresh to check its progress."
			page.Actions = append([]Action{
				{Label: "Refresh job", Op: "media-job", Key: id},
				{Label: "Cancel job", Op: "cancel-media", Key: id, Confirm: "Stop this job? The provider may already have received the request."},
			}, page.Actions...)
		} else {
			job.Status, job.Text = "interrupted", "The server stopped before recording an outcome. The provider may have received the request; it was not retried."
		}
	}
	shown, truncated := mcpSafeText(job.Text, mediaResultTextLimit)
	if truncated {
		shown += "\n[Text truncated]"
	}
	page.Text = fmt.Sprintf("Media job %s\n%s / %s — %s\n\n%s", id, job.Account, job.Operation, job.Status, shown)
	if job.Artifact != "" {
		name := id + "." + job.Artifact
		dir, err := openMediaDir(root, mediaJobDir, false)
		if err != nil {
			return Page{}, err
		}
		defer dir.Close()
		summary, err := mediaArtifactSummary(dir, name, job.Artifact)
		if err != nil {
			page.Text += "\n\nThe saved media file is unavailable or unreadable."
		} else {
			page.Text += "\n\nPrivate artifact: " + mediaJobDir + "/" + name + "\n" + summary
		}
	}
	if !active {
		page.Actions = append(page.Actions, Action{Label: "Remove job and artifact", Op: "review-remove-media", Key: id})
	}
	return page, nil
}

func reviewRemoveMedia(root *os.Root, id string) (Page, error) {
	job, err := getMediaJob(root, id)
	if err != nil {
		return Page{}, err
	}
	key, err := rememberMediaReview(mediaReview{root: root, op: "remove", filename: id})
	if err != nil {
		return Page{}, err
	}
	return Page{Text: fmt.Sprintf("Remove media job %s (%s / %s) and its local artifact?", id, job.Account, job.Operation), Actions: []Action{{
		Label: "Remove local copy", Op: "remove-media", Key: key, Confirm: "Permanently remove this job's record and local output? This cannot undo any provider request.",
	}}}, nil
}

func removeMediaJob(root *os.Root, key string) (Page, error) {
	mediaState.Lock()
	err := func() error {
		if !mediaState.enabled[root] {
			return ErrDisabled
		}
		review := mediaState.reviews[key]
		if review.root != root || review.op != "remove" || !time.Now().Before(review.expires) {
			return errMediaReview
		}
		delete(mediaState.reviews, key)
		id := review.filename
		if mediaState.active[id].root == root {
			return errors.New("Wait for this job to stop before removing it.")
		}
		dir, err := openMediaDir(root, mediaJobDir, false)
		if err != nil {
			return errMediaStorage
		}
		defer dir.Close()
		for _, ext := range []string{".wav", ".png", ".json"} {
			if err := dir.Remove(id+ext); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return errMediaStorage
			}
		}
		return nil
	}()
	mediaState.Unlock()
	if err != nil {
		return Page{}, err
	}
	return listMediaJobs(root)
}
