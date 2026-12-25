package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Pinned media model artifacts, mirroring the embed catalog pattern on
// :18261 (embed_catalog.py): every file carries its size and sha256; a
// download is only accepted after the digest matches. Sources are the
// upstream repos the artifacts ship in — mirrors are tried in order, so
// LAN devices can reach at least one (hf-mirror inside CN, ModelScope
// for the RapidOCR conversions).
type CatalogFile struct {
	Dest   string   `json:"dest"` // worker-relative target under ModelsDir
	Size   int64    `json:"size"`
	SHA256 string   `json:"sha256"`
	URLs   []string `json:"urls"`
}

type CatalogModel struct {
	ID    string        `json:"id"`
	Size  int64         `json:"size"`
	Files []CatalogFile `json:"files"`
}

const (
	hfSenseVoice = "https://hf-mirror.com/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/main/"
	hfDirect     = "https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/main/"
	hfMobileNet  = "https://hf-mirror.com/onnx-community/mobilenet_v2_1.0_224-ONNX/resolve/main/"
	hfMNDirect   = "https://huggingface.co/onnx-community/mobilenet_v2_1.0_224-ONNX/resolve/main/"
	msRapid      = "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/master/"
	hfRapid      = "https://hf-mirror.com/RapidAI/RapidOCR/resolve/main/"
)

func catalog() []CatalogModel {
	return []CatalogModel{
		{ID: "SenseVoice INT8", Size: 239233841 + 315894, Files: []CatalogFile{
			{Dest: "model.int8.onnx", Size: 239233841, SHA256: "c71f0ce00bec95b07744e116345e33d8cbbe08cef896382cf907bf4b51a2cd51",
				URLs: []string{hfSenseVoice + "model.int8.onnx", hfDirect + "model.int8.onnx"}},
			{Dest: "tokens.txt", Size: 315894, SHA256: "f449eb28dc567533d7fa59be34e2abca8784f771850c78a47fb731a31429a1dc",
				URLs: []string{hfSenseVoice + "tokens.txt", hfDirect + "tokens.txt"}},
		}},
		{ID: "RapidOCR Small", Size: 4745517 + 10857958 + 26249, Files: []CatalogFile{
			{Dest: "ocr/det.onnx", Size: 4745517, SHA256: "d2a7720d45a54257208b1e13e36a8479894cb74155a5efe29462512d42f49da9",
				URLs: []string{msRapid + "onnx/PP-OCRv4/det/ch_PP-OCRv4_det_mobile.onnx", hfRapid + "onnx/PP-OCRv4/det/ch_PP-OCRv4_det_mobile.onnx"}},
			{Dest: "ocr/rec.onnx", Size: 10857958, SHA256: "48fc40f24f6d2a207a2b1091d3437eb3cc3eb6b676dc3ef9c37384005483683b",
				URLs: []string{msRapid + "onnx/PP-OCRv4/rec/ch_PP-OCRv4_rec_mobile.onnx", hfRapid + "onnx/PP-OCRv4/rec/ch_PP-OCRv4_rec_mobile.onnx"}},
			{Dest: "ocr/keys.txt", Size: 26249, SHA256: "28b2362ad4ab2dc38769aa72feb535e3a9ddb3fd2a7585a05920e6393b1dc7f7",
				URLs: []string{msRapid + "paddle/PP-OCRv4/rec/ch_PP-OCRv4_rec_mobile/ppocr_keys_v1.txt", hfRapid + "paddle/PP-OCRv4/rec/ch_PP-OCRv4_rec_mobile/ppocr_keys_v1.txt"}},
		}},
		{ID: "MobileNet V2", Size: 14002696 + 69787, Files: []CatalogFile{
			{Dest: "mobilenet.onnx", Size: 14002696, SHA256: "2e731702ec8374128edfc9f7d344c44287e7791bb3c7ae25a628c2c2dec83ce6",
				URLs: []string{hfMobileNet + "onnx/model.onnx", hfMNDirect + "onnx/model.onnx"}},
			// the worker falls back to id2label in config.json when no
			// labels.txt exists (see local_media.py load_labels)
			{Dest: "config.json", Size: 69787, SHA256: "c802ceb4eff074d64e40aee394af7edc3b1ab69e5cf81cb64da299bf92f12b21",
				URLs: []string{hfMobileNet + "config.json", hfMNDirect + "config.json"}},
		}},
	}
}

// CatalogList returns every pinned model with its file table (internal
// callers: the search inventory reuses these paths for its status rows).
func CatalogList() []CatalogModel { return catalog() }

// CatalogByID looks up one catalog entry.
func CatalogByID(id string) (CatalogModel, bool) {
	for _, m := range catalog() {
		if m.ID == id {
			return m, true
		}
	}
	return CatalogModel{}, false
}

// CatalogJob is the download progress view, same shape as the embed
// catalog's job so the settings UI can reuse its polling pattern.
type CatalogJob struct {
	Model   string `json:"model"`
	Running bool   `json:"running"`
	Bytes   int64  `json:"bytes"`
	Error   string `json:"error"`
}

var jobMu sync.Mutex
var job CatalogJob

// CatalogStatus returns the pinned models plus the current download job.
// Only id + size leave the package; file pins stay internal.
func CatalogStatus() ([]CatalogModel, CatalogJob) {
	models := make([]CatalogModel, 0, 4)
	for _, m := range catalog() {
		models = append(models, CatalogModel{ID: m.ID, Size: m.Size})
	}
	jobMu.Lock()
	current := job
	jobMu.Unlock()
	return models, current
}

// ModelState reports whether every pinned file of the model is deployed
// (any model root) and, when not, which files are missing.
func ModelState(id string) (bool, []string) {
	model, ok := CatalogByID(id)
	if !ok {
		return false, nil
	}
	var missing []string
	for _, f := range model.Files {
		if !HasModel(f.Dest) {
			missing = append(missing, f.Dest)
		}
	}
	// a hand-placed labels.txt stays a valid alternative to the pinned
	// config.json (the worker reads either)
	if id == "MobileNet V2" && len(missing) == 1 && missing[0] == "config.json" && HasModel("labels.txt") {
		missing = nil
	}
	return len(missing) == 0, missing
}

// ErrBusy reports an existing download; ErrUnknown an unpinned model.
var ErrBusy = errors.New("已有下载任务，请稍后重试")
var ErrUnknown = errors.New("不支持该模型")

// StartDownload begins fetching one pinned model into ModelsDir. It
// returns immediately; progress is reported via CatalogStatus.
func StartDownload(id string) error {
	model, ok := CatalogByID(id)
	if !ok {
		return ErrUnknown
	}
	jobMu.Lock()
	if job.Running {
		jobMu.Unlock()
		return ErrBusy
	}
	job = CatalogJob{Model: id, Running: true}
	jobMu.Unlock()
	go fetch(model)
	return nil
}

func fetch(model CatalogModel) {
	err := ""
	defer func() {
		jobMu.Lock()
		job.Running = false
		job.Error = err
		jobMu.Unlock()
	}()
	dir := ModelsDir()
	if dir == "" {
		err = "模型目录未初始化"
		return
	}
	if info, e := os.Stat(dir); e != nil || !info.IsDir() {
		if e := os.MkdirAll(dir, 0o755); e != nil {
			err = "无法创建模型目录，请检查存储权限"
			return
		}
	}
	tmp, e := os.MkdirTemp(dir, ".partial-*")
	if e != nil {
		err = "无法创建临时目录，请检查存储权限"
		return
	}
	defer os.RemoveAll(tmp)
	for _, file := range model.Files {
		if HasModel(file.Dest) { // already deployed (any root): keep it
			continue
		}
		if e := fetchFile(tmp, file); e != nil {
			err = e.Error()
			return
		}
	}
	// all verified: move into place, oldest first so directories nest
	for _, file := range model.Files {
		if HasModel(file.Dest) {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(file.Dest))
		if e := os.MkdirAll(filepath.Dir(dst), 0o755); e != nil {
			err = "无法写入模型目录"
			return
		}
		if e := os.Rename(filepath.Join(tmp, filepath.Base(file.Dest)), dst); e != nil {
			err = "无法写入模型目录"
			return
		}
	}
}

// fetchFile streams one artifact from the first mirror that serves it,
// enforcing the pinned size and sha256 before it counts as downloaded.
func fetchFile(tmp string, file CatalogFile) error {
	var last error
	for _, url := range file.URLs {
		if e := fetchOne(url, tmp, file); e == nil {
			return nil
		} else {
			last = e
		}
	}
	return fmt.Errorf("下载失败，请检查网络后重试（%v）", last)
}

const fetchTimeout = 45 * time.Minute

func fetchOne(url, tmp string, file CatalogFile) error {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if e != nil {
		return e
	}
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	part, e := os.CreateTemp(tmp, ".dl-*")
	if e != nil {
		return e
	}
	defer os.Remove(part.Name())
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(part, h), io.LimitReader(resp.Body, file.Size+1))
	closeErr := part.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if n != file.Size {
		return errors.New("文件大小不符")
	}
	if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(file.SHA256) {
		return errors.New("文件校验失败")
	}
	jobMu.Lock()
	job.Bytes += n
	jobMu.Unlock()
	return os.Rename(part.Name(), filepath.Join(tmp, filepath.Base(file.Dest)))
}
