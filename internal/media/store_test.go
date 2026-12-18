package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
)

func tempStore(t *testing.T) *Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-media-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 10; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	path := filepath.Join(dir, "search.db")
	if err := db.Migrate(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func sampleResult() Result {
	return Result{
		Lines: []string{"[画面推测] dog、cat", "[文字] 发票 123"},
		Annotations: []Annotation{
			{Task: "image_classification", Start: 0, Labels: []Label{
				{Label: "dog", Confidence: 0.93}, {Label: "cat", Confidence: 0.55},
			}},
			{Task: "ocr", Start: 0, Text: "发票 123", Confidence: 0.88},
		},
	}
}

func TestRecordRoundTrip(t *testing.T) {
	st := tempStore(t)
	id := ModelIdentity{MobileNet: ModelMobileNet, MobileNetFP: "fp-mn",
		OCR: ModelOCR, OCRFC: "fp-ocr", ASR: ModelASR, ASRFC: "fp-asr"}
	if err := st.Record("/vol1/照片/a.jpg", "image", 1024, 1700000000, sampleResult(), id); err != nil {
		t.Fatalf("record: %v", err)
	}
	a, err := st.AssetByPath("/vol1/照片/a.jpg")
	if err != nil || a.MediaType != "image" || a.Size != 1024 {
		t.Fatalf("asset: %+v %v", a, err)
	}
	anns, err := st.CurrentAnnotations(a.ID)
	if err != nil || len(anns) != 2 {
		t.Fatalf("annotations: %v (%d)", err, len(anns))
	}
	byTask := map[string]AnnotationRow{}
	for _, an := range anns {
		byTask[an.Task] = an
	}
	if byTask["image_classification"].ModelID != ModelMobileNet ||
		byTask["image_classification"].Fingerprint != "fp-mn" {
		t.Fatalf("classification provenance: %+v", byTask["image_classification"])
	}
	var stored Annotation
	if err := json.Unmarshal(byTask["image_classification"].Result, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Labels) != 2 || stored.Labels[0].Label != "dog" || stored.Labels[0].Confidence != 0.93 {
		t.Fatalf("stored labels: %+v", stored)
	}

	// model tags came in from the classification
	tags, err := st.Tags(a.ID)
	if err != nil || len(tags) != 2 {
		t.Fatalf("tags: %v (%d)", err, len(tags))
	}
	for _, tg := range tags {
		if tg.Source != SourceModel {
			t.Fatalf("expected model tags only, got %+v", tg)
		}
	}
}

func TestUserTagsIsolatedFromModel(t *testing.T) {
	st := tempStore(t)
	if err := st.Record("/x/b.jpg", "image", 10, 1, sampleResult(), ModelIdentity{
		MobileNet: ModelMobileNet, MobileNetFP: "fp"}); err != nil {
		t.Fatal(err)
	}
	a, _ := st.AssetByPath("/x/b.jpg")

	// user adds their own tags — including one the model also used
	if err := st.SetUserTags("/x/b.jpg", []string{"我家狗", " dog "}); err != nil {
		t.Fatalf("set user tags: %v", err)
	}
	tags, _ := st.Tags(a.ID)
	var userCount int
	for _, tg := range tags {
		if tg.Source == SourceUser {
			userCount++
		}
	}
	// "dog" now exists as both a user and a model row — same tag, both kept
	if userCount != 2 {
		t.Fatalf("user tags: %+v", tags)
	}

	// re-analysis (new pass) must not touch the user rows
	if err := st.Record("/x/b.jpg", "image", 10, 2, sampleResult(), ModelIdentity{
		MobileNet: ModelMobileNet, MobileNetFP: "fp2"}); err != nil {
		t.Fatal(err)
	}
	tags, _ = st.Tags(a.ID)
	userCount = 0
	for _, tg := range tags {
		if tg.Source == SourceUser {
			userCount++
		}
	}
	if userCount != 2 {
		t.Fatalf("user tags were overwritten by re-analysis: %+v", tags)
	}

	// replacing user tags replaces only user tags
	if err := st.SetUserTags("/x/b.jpg", []string{"旅行"}); err != nil {
		t.Fatal(err)
	}
	tags, _ = st.Tags(a.ID)
	userCount, modelCount := 0, 0
	for _, tg := range tags {
		switch tg.Source {
		case SourceUser:
			userCount++
		case SourceModel:
			modelCount++
		}
	}
	if userCount != 1 || modelCount != 2 {
		t.Fatalf("after replace: user=%d model=%d %+v", userCount, modelCount, tags)
	}

	// unknown asset refused
	if err := st.SetUserTags("/nope/c.jpg", []string{"x"}); err != ErrNotFound {
		t.Fatalf("unknown asset: %v", err)
	}
}

func TestAnnotationHistoryRetained(t *testing.T) {
	st := tempStore(t)
	if err := st.Record("/x/v.mp4", "video", 10, 1, sampleResult(), ModelIdentity{
		MobileNet: ModelMobileNet, MobileNetFP: "fp1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Record("/x/v.mp4", "video", 10, 2, sampleResult(), ModelIdentity{
		MobileNet: ModelMobileNet, MobileNetFP: "fp2"}); err != nil {
		t.Fatal(err)
	}
	a, _ := st.AssetByPath("/x/v.mp4")
	anns, err := st.CurrentAnnotations(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, an := range anns {
		if an.Task == "image_classification" && an.Fingerprint != "fp2" {
			t.Fatalf("current annotation not the latest pass: %+v", an)
		}
	}
	// history rows still exist (is_current=0) — counted globally
	var n int
	if err := st.db.QueryRow(
		"SELECT COUNT(*) FROM media_annotations WHERE is_current=0").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 2 { // classification + ocr from pass 1
		t.Fatalf("history rows lost: %d", n)
	}
}

func TestListAssets(t *testing.T) {
	st := tempStore(t)
	for _, p := range []string{"/a/1.jpg", "/a/2.png", "/b/3.mp4"} {
		if err := st.Record(p, "image", 1, 1, sampleResult(), ModelIdentity{MobileNetFP: "f"}); err != nil {
			t.Fatal(err)
		}
	}
	assets, total, err := st.ListAssets("image", "", 10, 0)
	if err != nil || total != 3 || len(assets) != 3 {
		t.Fatalf("list: %v %d/%d", err, len(assets), total)
	}
	assets, total, _ = st.ListAssets("", "1.jpg", 10, 0)
	if total != 1 || assets[0].Path != "/a/1.jpg" {
		t.Fatalf("filter: %d %+v", total, assets)
	}
}
