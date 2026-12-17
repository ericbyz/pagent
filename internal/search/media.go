package search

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

const mediaWorker = "/opt/pagent-media/local_media.py"
const maxMediaBytes = 1 << 30

func (ix *Indexer) MediaReady() bool {
	cfg, ok := ix.Config()
	return ok && mediaAvailable(cfg.BaseURL)
}

func mediaAvailable(base string) bool {
	if strings.TrimRight(base, "/") != "http://127.0.0.1:18261/v1" {
		return false
	}
	for _, path := range []string{mediaWorker, "/usr/bin/ffmpeg", "/usr/bin/ffprobe", "/usr/bin/python3"} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// Stage only one file, with a private name. The decoder never receives
// NAS credentials, user-controlled input URLs or access to an HTTP server.
func (ix *Indexer) extractMedia(ctx context.Context, f taskFile, lowCPU bool) (string, error) {
	update := func(step MediaStep) {
		ix.mu.Lock()
		defer ix.mu.Unlock()
		if step.Stage != "" {
			step.started = ix.progress.Step.started
			if step.Stage != ix.progress.Step.Stage {
				step.started = time.Now()
			}
		}
		ix.progress.Step = step
	}
	update(MediaStep{Stage: "read"})
	defer update(MediaStep{})
	if f.Size > maxMediaBytes {
		return "", errors.New("媒体文件超过 1 GiB")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	var input io.ReadCloser
	var err error
	if f.client != nil {
		input, err = f.client.OpenFile(ctx, f.Path)
	} else {
		input, err = os.Open(f.Path)
	}
	if err != nil {
		return "", err
	}
	defer input.Close()
	tmp, err := os.CreateTemp(filepath.Dir(ix.storePath), ".media-*"+filepath.Ext(f.Name))
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(input, f.Size+1))
	closeErr := tmp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n != f.Size {
		return "", errors.New("媒体文件大小发生变化")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-IB", mediaWorker, f.Kind, tmp.Name())
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "PAGENT_PROGRESS=1"}
	if lowCPU {
		cmd.Env = append(cmd.Env, "PAGENT_MEDIA_LOW_CPU=1")
	}
	cmd.WaitDelay = 2 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	text, parseErr := readMedia(pipe, update)
	if parseErr != nil {
		cancel()
	}
	if err = cmd.Wait(); err != nil {
		return "", fmt.Errorf("媒体解码或识别失败: %w", err)
	}
	return text, parseErr
}

func readMedia(r io.Reader, update func(MediaStep)) (string, error) {
	dec := json.NewDecoder(r)
	for {
		var data json.RawMessage
		if err := dec.Decode(&data); err != nil {
			return "", err
		}
		if data[0] == '[' {
			var parts []string
			if err := json.Unmarshal(data, &parts); err != nil {
				return "", err
			}
			return strings.Join(parts, "\n"), nil
		}
		var step MediaStep
		if err := json.Unmarshal(data, &step); err != nil {
			return "", err
		}
		update(step)
	}
}

type MediaModel struct {
	ID        string `json:"id"`
	Size      int64  `json:"size"`
	Installed bool   `json:"installed"`
}

func mediaModels() []MediaModel {
	return modelInventory(filepath.Dir(mediaWorker))
}

func modelInventory(dir string) []MediaModel {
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
			info, err := os.Lstat(filepath.Join(dir, file))
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				m.Installed = false
				continue
			}
			m.Size += info.Size()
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
