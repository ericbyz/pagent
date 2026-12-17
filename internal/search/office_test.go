package search

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zipOf builds an in-memory archive for officeText tests.
func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestOfficeText(t *testing.T) {
	docx := zipOf(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="w"><w:body>
			<w:p><w:r><w:t>季度备份策略</w:t></w:r></w:p>
			<w:p><w:r><w:t>Retention is 30 days.</w:t></w:r></w:p></w:body></w:document>`,
		"word/styles.xml": `<w:styles><w:style w:styleId="Heading1"/></w:styles>`,
	})
	got := officeText(".docx", docx)
	if !strings.Contains(got, "季度备份策略") || !strings.Contains(got, "Retention is 30 days.") {
		t.Fatalf("docx text = %q", got)
	}
	if strings.Contains(got, "Heading1") {
		t.Fatalf("non-content part leaked: %q", got)
	}

	xlsx := zipOf(t, map[string]string{
		"xl/sharedStrings.xml": `<sst><si><t>Revenue</t></si><si><t>Quarterly total</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="s"><v>0</v></c>
			<c t="inlineStr"><is><t>42</t></is></c></row></sheetData></worksheet>`,
	})
	got = officeText(".xlsx", xlsx)
	if !strings.Contains(got, "Revenue") || !strings.Contains(got, "Quarterly total") || !strings.Contains(got, "42") {
		t.Fatalf("xlsx text = %q", got)
	}
	if strings.Contains(got, "0") {
		t.Fatalf("shared-string index leaked: %q", got)
	}

	pptx := zipOf(t, map[string]string{
		"ppt/slides/slide1.xml":            `<p:sld><a:t>Backup plan</a:t></p:sld>`,
		"ppt/notesSlides/notesSlide1.xml":  `<p:notes><a:t>speaker notes</a:t></p:notes>`,
		"ppt/slides/_rels/slide1.xml.rels": `<Relationships><a:t>nope</a:t></Relationships>`,
	})
	got = officeText(".pptx", pptx)
	if !strings.Contains(got, "Backup plan") || !strings.Contains(got, "speaker notes") {
		t.Fatalf("pptx text = %q", got)
	}
	if strings.Contains(got, "nope") {
		t.Fatalf("rels leaked: %q", got)
	}

	epub := zipOf(t, map[string]string{
		"META-INF/container.xml": `<container/>`,
		"OEBPS/ch1.xhtml":        `<html><body><p>Chapter&nbsp;One</p><p>Rain&#39;s day</p></body></html>`,
	})
	got = officeText(".epub", epub)
	if !strings.Contains(got, "Chapter") || !strings.Contains(got, "Rain's day") {
		t.Fatalf("epub text = %q", got)
	}
	if strings.Contains(got, "container") {
		t.Fatalf("meta-inf leaked: %q", got)
	}

	if got := officeText(".docx", []byte("not a zip")); got != "" {
		t.Fatalf("broken archive yielded %q", got)
	}
}

func TestFileChunksLargeTextPartial(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big-book.txt")
	body := strings.Repeat("这是一本超过一兆字节的书。", 40000) // ~1.9 MiB UTF-8
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := fileChunks(context.Background(), path, KindDocument, "big-book.txt", info.Size(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) == 0 {
		t.Fatalf("large text file produced no chunks (size %d)", info.Size())
	}
}

func TestFileChunksOffice(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.docx")
	docx := zipOf(t, map[string]string{
		"word/document.xml": `<w:document><w:body><w:p><w:t>Project Apollo status</w:t></w:p></w:body></w:document>`,
	})
	if err := os.WriteFile(path, docx, 0o644); err != nil {
		t.Fatal(err)
	}
	chunks, err := fileChunks(context.Background(), path, KindDocument, "report.docx", int64(len(docx)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) == 0 || !strings.Contains(strings.Join(chunks, " "), "Project Apollo status") {
		t.Fatalf("docx chunks = %v", chunks)
	}
}
