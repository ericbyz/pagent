// Package media implements the Media Manager (V2 M04): one invocation
// wrapper around the /opt/pagent-media worker, structured annotation
// persistence (assets / annotations / tags) and the media.analyze job.
// User tags and model tags are isolated by the source column, so
// re-analysis never overwrites user curation (V2 §6.4).
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// WorkerPath is the deployed media worker (source: scripts/local_media.py).
const WorkerPath = "/opt/pagent-media/local_media.py"

// MaxBytes caps one staged file.
const MaxBytes = 1 << 30

// Step mirrors one progress line of the worker.
type Step struct {
	Elapsed int64  `json:"elapsed"`
	Stage   string `json:"stage"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
}

// Label is one classification hit with its confidence.
type Label struct {
	Label      string  `json:"label"`
	Confidence float64 `json:"confidence"`
}

// Annotation is one structured model result. Task is one of
// "image_classification" | "ocr" | "asr"; Start is the second offset for
// video frames / speech segments, 0 for still images.
type Annotation struct {
	Task       string  `json:"task"`
	Start      int     `json:"start,omitempty"`
	Text       string  `json:"text,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	Labels     []Label `json:"labels,omitempty"`
}

// Result is the structured outcome of one worker run: the display lines
// (same shape as the legacy protocol) plus optional structured
// annotations (emitted only when the host sets PAGENT_STRUCTURED=1).
type Result struct {
	Lines       []string
	Annotations []Annotation
}

// ExtractOptions describes the file to analyze.
type ExtractOptions struct {
	Kind string // image | audio | video (search classify)
	Path string // staging source (local path or TOS-staged copy)
	Name string
	Size int64
	// StageDir is a writable scratch directory for the private copy the
	// worker reads (the store directory; TOS paths are not writable).
	StageDir string
	LowCPU   bool
	// Open stages the source file. Default is a plain os.Open; callers
	// indexing TOS-managed shares supply a delegated opener because the
	// pagent service user has no OS-level read on those volumes.
	Open func(ctx context.Context, path string) (io.ReadCloser, error)
}

// Available reports whether local media analysis can run: the worker and
// ffmpeg/ffprobe must exist.
func Available() bool {
	for _, path := range []string{WorkerPath, "/usr/bin/ffmpeg", "/usr/bin/ffprobe", "/usr/bin/python3"} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// Extract stages one private copy and runs the worker. progress may be
// nil. The worker never receives NAS credentials or user-controlled URLs.
func Extract(ctx context.Context, o ExtractOptions, progress func(Step)) (Result, error) {
	if o.Size > MaxBytes {
		return Result{}, errors.New("媒体文件超过 1 GiB")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	// Default to a plain os.Open; TOS-managed shares must supply a
	// delegated opener — the pagent service user has no OS-level read on
	// platform-managed volumes (review §10), so indexing hands over the
	// TOS client it walked the tree with.
	open := o.Open
	if open == nil {
		open = func(_ context.Context, path string) (io.ReadCloser, error) {
			return os.Open(path)
		}
	}
	input, err := open(ctx, o.Path)
	if err != nil {
		return Result{}, err
	}
	defer input.Close()
	if o.StageDir == "" {
		return Result{}, errors.New("media: StageDir is required")
	}
	tmp, err := os.CreateTemp(o.StageDir, ".media-*"+filepath.Ext(o.Name))
	if err != nil {
		return Result{}, err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(input, o.Size+1))
	closeErr := tmp.Close()
	if err != nil {
		return Result{}, err
	}
	if closeErr != nil {
		return Result{}, closeErr
	}
	if n != o.Size {
		return Result{}, errors.New("媒体文件大小发生变化")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-IB", WorkerPath, o.Kind, tmp.Name())
	cmd.Dir = o.StageDir // scratch dir, never the repo
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "PAGENT_PROGRESS=1",
		"PAGENT_STRUCTURED=1"}
	// model fallback dir shared with this package's Resolve (worker root
	// first, data dir second) — see models.go
	if modelsDir != "" {
		cmd.Env = append(cmd.Env, "PAGENT_MEDIA_MODELS="+modelsDir)
	}
	if o.LowCPU {
		cmd.Env = append(cmd.Env, "PAGENT_MEDIA_LOW_CPU=1")
	}
	cmd.WaitDelay = 2 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	if err = cmd.Start(); err != nil {
		return Result{}, err
	}
	res, parseErr := parseResult(pipe, progress)
	if parseErr != nil {
		cancel()
	}
	if err = cmd.Wait(); err != nil {
		return Result{}, fmt.Errorf("媒体解码或识别失败: %w", err)
	}
	return res, parseErr
}

// parseResult consumes the worker protocol: progress objects, an optional
// {"annotations":[...]} object (PAGENT_STRUCTURED), and the final text
// array. A legacy worker without the annotations object parses the same.
func parseResult(r io.Reader, progress func(Step)) (Result, error) {
	dec := json.NewDecoder(r)
	var res Result
	for {
		var data json.RawMessage
		if err := dec.Decode(&data); err != nil {
			return res, err
		}
		switch data[0] {
		case '[':
			if err := json.Unmarshal(data, &res.Lines); err != nil {
				return res, err
			}
			return res, nil
		case '{':
			var probe struct {
				Stage       string       `json:"stage"`
				Done        int          `json:"done"`
				Total       int          `json:"total"`
				Annotations []Annotation `json:"annotations"`
			}
			if err := json.Unmarshal(data, &probe); err != nil {
				return res, err
			}
			if probe.Annotations != nil {
				res.Annotations = probe.Annotations
				continue
			}
			if progress != nil {
				progress(Step{Stage: probe.Stage, Done: probe.Done, Total: probe.Total})
			}
		default:
			return res, fmt.Errorf("media: unexpected worker output %c…", data[0])
		}
	}
}

// Text flattens the display lines (the transcript stored in media_text).
func (r Result) Text() string { return strings.Join(r.Lines, "\n") }
