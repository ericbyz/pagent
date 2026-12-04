// Command stub-llm is a minimal OpenAI chat-completions stand-in for
// end-to-end tests: it streams a fixed reply as SSE deltas, which is all
// pi's openai-completions client needs.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"time"
)

func main() {
	port := flag.Int("port", 8099, "listen port")
	reply := flag.String("reply", "Hello from the stub model! I can confirm the pagent chat pipeline works end to end.", "reply text")
	flag.Parse()

	// /v1/embeddings: deterministic bag-of-character-bigrams vectors (dim 64)
	// so index/retrieve plumbing is testable without a real embedding model.
	http.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		out := make([]map[string]any, 0, len(body.Input))
		for i, s := range body.Input {
			v := stubEmbed(s)
			fs := make([]float64, len(v))
			for j, f := range v {
				fs[j] = float64(f)
			}
			out = append(out, map[string]any{"index": i, "embedding": fs})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": out})
	})

	http.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)

		if !body.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"stub","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, *reply)
			return
		}
		for _, word := range splitWords(*reply) {
			fmt.Fprintf(w, "data: {\"id\":\"stub\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", word)
			fl.Flush()
			time.Sleep(60 * time.Millisecond)
		}
		fmt.Fprint(w, "data: {\"id\":\"stub\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	})

	log.Printf("stub-llm listening on 127.0.0.1:%d", *port)
	log.Fatal(http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", *port), nil))
}

func splitWords(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ' ' {
			if i > start {
				out = append(out, s[start:i]+" ")
			}
			start = i + 1
		}
	}
	return out
}

// stubEmbed maps text into a fixed 64-dim vector from character bigram
// hashes, L2-normalised. Semantically meaningless but deterministic and
// collision-tolerant enough to exercise ranking.
func stubEmbed(s string) []float32 {
	v := make([]float32, 64)
	rs := []rune(s)
	for i := 0; i+1 < len(rs); i++ {
		h := (int(rs[i])*31 + int(rs[i+1])*17) % (64 * 97)
		v[h%64] += 1
	}
	var norm float64
	for _, f := range v {
		norm += float64(f) * float64(f)
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] /= float32(norm)
	}
	return v
}
