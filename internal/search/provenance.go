package search

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ericbyz/pagent/internal/media"
)

// FileIndex describes the saved index, not the currently selected settings.
type FileIndex struct {
	Model   string   `json:"model,omitempty"`
	Current bool     `json:"current"`
	Scope   string   `json:"scope"` // none, content, filename, media or media_empty
	Tasks   []string `json:"tasks,omitempty"`
}

// Load only the visible page (or ranked hits) in a single query. An old
// fingerprint that cannot be resolved must not inherit a new model's name.
func (s *Store) indexLabels(paths []string) (map[string]*FileIndex, error) {
	out := make(map[string]*FileIndex, len(paths))
	if len(paths) == 0 {
		return out, nil
	}
	args := make([]any, len(paths))
	for i, p := range paths {
		args[i] = p
	}
	rows, err := s.db.Query(`SELECT f.path,f.kind,coalesce(m.model,''),
 coalesce(nullif(d.model_name,''),sp.model_id,''),t.text,
 EXISTS(SELECT 1 FROM chunks c WHERE c.path=f.path AND c.mtime=f.mtime AND length(c.vec)>0)
 FROM files f LEFT JOIN file_models m ON m.path=f.path
 LEFT JOIN file_index_details d ON d.path=f.path
 LEFT JOIN ai_index_spaces sp ON sp.space_id='legacy:' || m.model
 LEFT JOIN media_text t ON t.path=f.path AND t.mtime=f.mtime
 WHERE f.path IN (`+strings.Repeat("?,", len(paths)-1)+"?)", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var path, kind, tag, name string
		var text sql.NullString
		var hasVectors bool
		if err := rows.Scan(&path, &kind, &tag, &name, &text, &hasVectors); err != nil {
			return nil, err
		}
		if !hasVectors {
			out[path] = &FileIndex{Scope: "none"}
			continue
		}
		info := &FileIndex{Scope: "content", Model: name, Current: tag != "" && tag == s.model && s.modelName != ""}
		if info.Current {
			info.Model = s.modelName
		}
		if strings.HasPrefix(info.Model, "http://") || strings.HasPrefix(info.Model, "https://") || strings.HasPrefix(info.Model, "remote:http") {
			info.Model = ""
		}
		if kind != KindDocument {
			info.Scope = "filename"
			if text.Valid {
				info.Scope = "media"
				if text.String == "" {
					info.Scope = "media_empty"
				}
				// Match the worker's saved line headers, including pre-V2 transcripts.
				// Installed models alone are not evidence of a result for this file.
				var speech, ocr, vision bool
				for line := range strings.SplitSeq(text.String, "\n") {
					head, _, ok := strings.Cut(line, "]")
					if !ok || !strings.HasPrefix(head, "[") {
						continue
					}
					speech = speech || strings.HasSuffix(head, "语音")
					ocr = ocr || strings.HasSuffix(head, "文字")
					vision = vision || strings.HasSuffix(head, "画面推测")
				}
				if speech {
					info.Tasks = append(info.Tasks, media.ModelASR)
				}
				if ocr {
					info.Tasks = append(info.Tasks, media.ModelOCR)
				}
				if vision {
					info.Tasks = append(info.Tasks, media.ModelMobileNet)
				}
			}
		}
		out[path] = info
	}
	return out, rows.Err()
}

type savedIndex struct {
	mtime, size        int64
	kind, profile      string
	embedded, analyzed bool
}

func (r savedIndex) matches(mt, size int64, kind string) bool {
	return r.mtime == mt && r.size == size && r.kind == kind
}

func (r savedIndex) canReuseMedia(profile string) bool {
	return r.analyzed && r.profile == profile
}

// A complete legacy embedding does not imply coverage in a new vector
// space. Check every position in the target, including interrupted builds.
func (s *Store) savedIndexes() (map[string]savedIndex, error) {
	query := `SELECT f.path,f.mtime,f.size,f.kind,
 m.model=?,
 t.path IS NOT NULL,coalesce(d.media_profile,'')
 FROM files f
 JOIN file_models m ON m.path=f.path
 LEFT JOIN file_index_details d ON d.path=f.path
 LEFT JOIN media_text t ON t.path=f.path AND t.mtime=f.mtime
 JOIN chunks c ON c.path=f.path AND c.mtime=f.mtime
 WHERE d.file_size IS NULL OR d.file_size=f.size
 GROUP BY f.path
 HAVING (d.parts IS NULL OR count(*)=d.parts)
 AND min(c.pos)=0 AND max(c.pos)=count(*)-1 AND count(DISTINCT c.pos)=count(*)
 AND min(length(c.vec))>0 AND min(length(c.vec))=max(length(c.vec))
 AND min(length(c.vec))%4=0`
	args := []any{s.model}
	if s.writeSpace != "" {
		query += ` AND min(EXISTS(SELECT 1 FROM chunk_embeddings e
  WHERE e.space_id=? AND e.path=c.path AND e.mtime=c.mtime AND e.pos=c.pos
  AND length(e.vector)=length(c.vec) AND length(e.vector)=4*e.dimensions))=1`
		args = append(args, s.writeSpace)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]savedIndex{}
	for rows.Next() {
		var path string
		var r savedIndex
		if err := rows.Scan(&path, &r.mtime, &r.size, &r.kind, &r.embedded, &r.analyzed, &r.profile); err != nil {
			return nil, err
		}
		out[path] = r
	}
	return out, rows.Err()
}

// KnownMtimes is the legacy view of complete records for this model.
func (s *Store) KnownMtimes(withMedia bool) (map[string]int64, error) {
	saved, err := s.savedIndexes()
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for path, r := range saved {
		if r.embedded && (!withMedia || r.kind == KindDocument || r.analyzed) {
			out[path] = r.mtime
		}
	}
	return out, nil
}

// Use a per-kind worker/model stamp so an OCR update does not invalidate
// speech-only files. Stat the installed artifacts once per job, not per file.
func mediaProfiles() map[string]string {
	const v4 = "runtime/rapidocr_onnxruntime/models/"
	stamp := func(names ...string) string {
		var b strings.Builder
		for _, name := range names {
			p, ok := media.Resolve(name)
			if !ok {
				continue
			}
			if f, err := os.Stat(p); err == nil {
				fmt.Fprintf(&b, "%s=%d/%d;", name, f.Size(), f.ModTime().UnixNano())
			}
		}
		return b.String()
	}
	worker := "v1;" + stamp(filepath.Base(media.WorkerPath))
	speech := stamp("model.int8.onnx", "tokens.txt")
	vision := stamp("mobilenet.onnx", "labels.txt", "config.json")
	ocr := stamp(v4+"ch_PP-OCRv4_det_infer.onnx", v4+"ch_PP-OCRv4_rec_infer.onnx", v4+"ch_ppocr_mobile_v2.0_cls_infer.onnx")
	imageOCR := stamp("ocr/rec.onnx", "ocr/det.onnx", "ocr/keys.txt")
	if imageOCR == "" {
		imageOCR = ocr
	}
	return map[string]string{KindAudio: worker + speech, KindVideo: worker + speech + vision + ocr, KindImage: worker + vision + imageOCR}
}
