package media

import (
	"strings"
	"testing"
)

func TestParseResultLegacy(t *testing.T) {
	var steps []Step
	res, err := parseResult(strings.NewReader(`{"stage":"video","done":0,"total":2}
{"stage":"speech","done":1,"total":1}
["a","b"]`), func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "a\nb" || len(steps) != 2 || steps[1].Done != 1 {
		t.Fatalf("legacy parse: %q %+v %v", res.Text(), steps, err)
	}
	if len(res.Annotations) != 0 {
		t.Fatalf("legacy stream must not carry annotations: %+v", res.Annotations)
	}
	if _, err := parseResult(strings.NewReader("{}"), nil); err == nil {
		t.Fatal("accepted truncated stream")
	}
}

func TestParseResultStructured(t *testing.T) {
	res, err := parseResult(strings.NewReader(`{"annotations":[{"task":"asr","start":25,"text":"你好"},{"task":"image_classification","start":0,"labels":[{"label":"dog","confidence":0.93}]},{"task":"ocr","start":0,"text":"发票","confidence":0.88}]}
["[文字] 发票","[画面推测] dog","[00:25 语音] 你好"]`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "[文字] 发票\n[画面推测] dog\n[00:25 语音] 你好" {
		t.Fatalf("lines: %q", res.Text())
	}
	if len(res.Annotations) != 3 {
		t.Fatalf("annotations: %+v", res.Annotations)
	}
	if res.Annotations[0].Task != "asr" || res.Annotations[0].Start != 25 || res.Annotations[0].Text != "你好" {
		t.Fatalf("asr: %+v", res.Annotations[0])
	}
	if res.Annotations[1].Labels[0].Label != "dog" || res.Annotations[1].Labels[0].Confidence != 0.93 {
		t.Fatalf("labels: %+v", res.Annotations[1].Labels)
	}
	if res.Annotations[2].Confidence != 0.88 {
		t.Fatalf("ocr confidence: %+v", res.Annotations[2])
	}
}
