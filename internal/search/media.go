package search

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
	Runtime bool `json:"runtime"`
}

func (g MediaGate) OK() bool { return g.Worker && g.FFmpeg && g.FFProbe && g.Python && g.Runtime }

// Import the actual native extensions under the worker's isolated Python.
// Status is polled frequently. Cache successful probes and retry failures
// after repair without restarting the NAS.
var runtimeProbe struct {
	sync.Mutex
	validUntil time.Time
	ok         bool
}

func runtimeReady() bool {
	runtimeProbe.Lock()
	defer runtimeProbe.Unlock()
	if time.Now().Before(runtimeProbe.validUntil) {
		return runtimeProbe.ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-IB", "-c",
		"import sys; sys.path[:0] = ['/opt/pagent-media/runtime', '/opt/pagent-embed/runtime']; import cv2, numpy, onnxruntime, rapidocr_onnxruntime, sherpa_onnx")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "OPENBLAS_NUM_THREADS=1", "OMP_NUM_THREADS=1"}
	runtimeProbe.ok = cmd.Run() == nil
	ttl := 30 * time.Second
	if runtimeProbe.ok {
		ttl = 10 * time.Minute
	}
	runtimeProbe.validUntil = time.Now().Add(ttl)
	return runtimeProbe.ok
}

func mediaGate() MediaGate {
	stat := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
	gate := MediaGate{
		Worker:  stat(media.WorkerPath),
		FFmpeg:  stat("/usr/bin/ffmpeg"),
		FFProbe: stat("/usr/bin/ffprobe"),
		Python:  stat("/usr/bin/python3"),
	}
	gate.Runtime = gate.Worker && gate.Python && runtimeReady()
	return gate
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
	// the downloadable models follow the pinned catalog (internal/media);
	// PP-OCRv4 ships inside the media component's vendored runtime instead
	const v4 = "runtime/rapidocr_onnxruntime/models/"
	var out []MediaModel
	for _, m := range media.CatalogList() {
		row := MediaModel{ID: m.ID, Installed: true}
		for _, f := range m.Files {
			if p, ok := media.Resolve(f.Dest); ok {
				if info, err := os.Stat(p); err == nil {
					row.Size += info.Size()
				}
				continue
			}
			row.Installed = false
			row.Missing = append(row.Missing, f.Dest)
		}
		// a hand-placed labels.txt stays valid for MobileNet (worker reads
		// labels.txt or config.json id2label)
		if m.ID == "MobileNet V2" && len(row.Missing) == 1 && row.Missing[0] == "config.json" && media.HasModel("labels.txt") {
			row.Missing, row.Installed = nil, true
		}
		out = append(out, row)
	}
	v4row := MediaModel{ID: "PP-OCRv4", Installed: true}
	for _, file := range []string{
		v4 + "ch_PP-OCRv4_det_infer.onnx", v4 + "ch_PP-OCRv4_rec_infer.onnx", v4 + "ch_ppocr_mobile_v2.0_cls_infer.onnx",
	} {
		if p, ok := media.Resolve(file); ok {
			if info, err := os.Stat(p); err == nil {
				v4row.Size += info.Size()
			}
			continue
		}
		v4row.Installed = false
		v4row.Missing = append(v4row.Missing, file)
	}
	out = append(out, v4row)
	return out
}

var ErrMediaFailed = errors.New("上次媒体识别失败，文件仍可按名称查找。请检查媒体组件后重试。")
var ErrNotIndexed = errors.New("文件未索引或不在当前资料库范围内")

// MediaText is the original timed transcript, without embedding chunk overlap.
func (ix *Indexer) MediaText(path string) (string, error) {
	if !ix.Indexed(path) {
		return "", ErrNotIndexed
	}
	st, done, err := ix.openStore()
	if err != nil {
		return "", err
	}
	defer done()
	var text string
	err = st.db.QueryRow("SELECT text FROM media_text JOIN files USING(path,mtime) WHERE path=?", path).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) && ix.jobStore != nil {
		// Only report the last media attempt for this tenant. Never return
		// raw worker errors or unrelated historical file names to the UI.
		var status string
		historyErr := st.db.QueryRow(`SELECT i.status FROM ai_job_items i JOIN ai_jobs j USING(job_id)
			WHERE i.item_key=? AND j.job_type=? AND json_extract(j.payload_json,'$.media')=1
			ORDER BY i.updated_at DESC, i.rowid DESC LIMIT 1`, path, ReindexJobType).Scan(&status)
		if historyErr == nil && status == "FAILED" {
			return "", ErrMediaFailed
		}
		if historyErr != nil && !errors.Is(historyErr, sql.ErrNoRows) {
			return "", historyErr
		}
	}
	return text, err
}
