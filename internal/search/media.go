package search

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/media"
)

// maxMediaBytes caps staged media; enforced inside media.Extract.
const maxMediaBytes = media.MaxBytes

func (ix *Indexer) MediaReady() bool {
	cfg, ok := ix.Config()
	return ok && mediaAvailable(cfg.BaseURL)
}

func mediaAvailable(base string) bool {
	if strings.TrimRight(base, "/") != "http://127.0.0.1:18261/v1" {
		return false
	}
	return mediaGate().OK()
}

// MediaGate is the worker-level dependency check behind media recognition:
// the worker script and its ffmpeg/ffprobe/python3 tooling. These are
// shipped by the media component package, not downloadable as models.
type MediaGate struct {
	Worker  bool `json:"worker"`
	FFmpeg  bool `json:"ffmpeg"`
	FFProbe bool `json:"ffprobe"`
	Python  bool `json:"python"`
}

func (g MediaGate) OK() bool { return g.Worker && g.FFmpeg && g.FFProbe && g.Python }

func mediaGate() MediaGate {
	stat := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
	return MediaGate{
		Worker:  stat(media.WorkerPath),
		FFmpeg:  stat("/usr/bin/ffmpeg"),
		FFProbe: stat("/usr/bin/ffprobe"),
		Python:  stat("/usr/bin/python3"),
	}
}

// Stage only one file, with a private name. The decoder never receives
// NAS credentials, user-controlled input URLs or access to an HTTP server.
// Returns the structured worker result (display lines + annotations).
func (ix *Indexer) extractMedia(ctx context.Context, f taskFile, lowCPU bool) (media.Result, error) {
	update := func(step media.Step) {
		ix.mu.Lock()
		defer ix.mu.Unlock()
		started := ix.progress.Step.started
		if step.Stage != "" && step.Stage != ix.progress.Step.Stage {
			started = time.Now()
		}
		ix.progress.Step = MediaStep{
			Elapsed: step.Elapsed, Stage: step.Stage, Done: step.Done, Total: step.Total,
			started: started,
		}
	}
	update(media.Step{Stage: "read"})
	defer update(media.Step{})
	// stage through the same channel the directory listing used: local
	// files open directly, TOS shares go through the delegated client
	// (the service user cannot os.Open platform-managed volumes)
	openFile := func(ctx context.Context, path string) (io.ReadCloser, error) {
		if f.client != nil {
			return f.client.OpenFile(ctx, path)
		}
		return os.Open(path)
	}
	return media.Extract(ctx, media.ExtractOptions{
		Kind: f.Kind, Path: f.Path, Name: f.Name, Size: f.Size,
		StageDir: filepath.Dir(ix.storePath), LowCPU: lowCPU, Open: openFile,
	}, update)
}

type MediaModel struct {
	ID        string   `json:"id"`
	Size      int64    `json:"size"`
	Installed bool     `json:"installed"`
	Missing   []string `json:"missing,omitempty"` // worker-relative files not deployed
}

func mediaModels() []MediaModel {
	const v4 = "runtime/rapidocr_onnxruntime/models/"
	var out []MediaModel
	for _, files := range [][]string{
		{"SenseVoice INT8", "model.int8.onnx", "tokens.txt"},
		{"PP-OCRv6 Small", "ocr/det.onnx", "ocr/rec.onnx", "ocr/keys.txt"},
		{"PP-OCRv4", v4 + "ch_PP-OCRv4_det_infer.onnx", v4 + "ch_PP-OCRv4_rec_infer.onnx", v4 + "ch_ppocr_mobile_v2.0_cls_infer.onnx"},
		{"MobileNet V2", "mobilenet.onnx", "labels.txt"},
	} {
		m := MediaModel{ID: files[0], Installed: true}
		for _, file := range files[1:] {
			if p, ok := media.Resolve(file); ok {
				if info, err := os.Stat(p); err == nil {
					m.Size += info.Size()
				}
				continue
			}
			m.Installed = false
			m.Missing = append(m.Missing, file)
		}
		out = append(out, m)
	}
	return out
}

// MediaText is the original timed transcript, without embedding chunk overlap.
func (ix *Indexer) MediaText(path string) (string, error) {
	if !ix.Indexed(path) {
		return "", errors.New("文件未索引")
	}
	st, done, err := ix.openStore()
	if err != nil {
		return "", err
	}
	defer done()
	var text string
	err = st.db.QueryRow("SELECT text FROM media_text JOIN files USING(path,mtime) WHERE path=?", path).Scan(&text)
	return text, err
}
