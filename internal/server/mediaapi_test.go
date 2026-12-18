package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/media"
)

func wireMedia(t *testing.T, s *Server) *media.Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-mediaapi")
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
	st, err := media.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	s.SetMedia(st, nil) // reads only; submit not under test here
	return st
}

// Q-2: every media route answers 401 without credentials.
func TestMediaRequiresAuth(t *testing.T) {
	ts := newTestServer(t)
	for _, path := range []string{
		"/api/media/assets",
		"/api/media/assets/as_x",
		"/api/media/assets/as_x/annotations",
		"/api/media/assets/as_x/tags",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/media/assets/as_x/tags",
		strings.NewReader(`{"tags":["x"]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthed PUT: status %d, want 401", resp.StatusCode)
	}
}

func TestMediaAPIFlow(t *testing.T) {
	ts, s := newAuthedTestServer(t)
	st := wireMedia(t, s)
	id := modelIdentityForTest()
	if err := st.Record("/vol1/照片/a.jpg", "image", 2048, 1700000000, sampleResultForTest(), id); err != nil {
		t.Fatal(err)
	}
	asset, err := st.AssetByPath("/vol1/照片/a.jpg")
	if err != nil {
		t.Fatal(err)
	}

	// list
	resp, err := ts.Client().Get(ts.URL + "/api/media/assets?kind=image")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Assets []media.Asset `json:"assets"`
		Total  int           `json:"total"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if resp.StatusCode != 200 || list.Total != 1 || len(list.Assets) != 1 {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}

	// annotations with provenance
	resp, err = ts.Client().Get(ts.URL + "/api/media/assets/" + asset.ID + "/annotations")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Annotations []media.AnnotationRow `json:"annotations"`
	}
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if len(got.Annotations) != 1 || got.Annotations[0].ModelID != media.ModelMobileNet {
		t.Fatalf("annotations: %+v", got.Annotations)
	}

	// tags: model tags from classification, then user PUT replaces only user
	resp, err = ts.Client().Get(ts.URL + "/api/media/assets/" + asset.ID + "/tags")
	if err != nil {
		t.Fatal(err)
	}
	var tags struct {
		Tags []media.Tag `json:"tags"`
	}
	json.NewDecoder(resp.Body).Decode(&tags)
	resp.Body.Close()
	if len(tags.Tags) != 2 {
		t.Fatalf("model tags: %+v", tags.Tags)
	}

	// validation: bad JSON → 400
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/media/assets/"+asset.ID+"/tags",
		strings.NewReader(`{`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad json: %d", resp.StatusCode)
	}
	// unknown asset → 404
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/media/assets/as_unknown/tags",
		strings.NewReader(`{"tags":["x"]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown asset: %d", resp.StatusCode)
	}

	// user tags replace only user rows
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/media/assets/"+asset.ID+"/tags",
		strings.NewReader(`{"tags":["家庭","旅行"]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	json.NewDecoder(resp.Body).Decode(&tags)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(tags.Tags) != 4 { // model dog+cat, user 家庭+旅行
		t.Fatalf("after put: %d %+v", resp.StatusCode, tags.Tags)
	}
	userRows := 0
	for _, tg := range tags.Tags {
		if tg.Source == media.SourceUser {
			userRows++
		}
	}
	if userRows != 2 {
		t.Fatalf("user rows: %+v", tags.Tags)
	}
}

func modelIdentityForTest() media.ModelIdentity {
	return media.ModelIdentity{MobileNet: media.ModelMobileNet, MobileNetFP: "fp",
		OCR: media.ModelOCR, OCRFC: "fp-ocr", ASR: media.ModelASR, ASRFC: "fp-asr"}
}

func sampleResultForTest() media.Result {
	return media.Result{
		Lines: []string{"[画面推测] dog、cat"},
		Annotations: []media.Annotation{
			{Task: "image_classification", Labels: []media.Label{
				{Label: "dog", Confidence: 0.9}, {Label: "cat", Confidence: 0.5},
			}},
		},
	}
}
