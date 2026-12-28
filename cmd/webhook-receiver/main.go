// Command webhook-receiver is the other side of a webhook: a small server like a user would
// run. It checks the signature of every delivery and handles each event once. It can also
// play a receiver that is broken or slow.
package main

import (
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/theaveasso/cnpg/internal/webhook/signature"
)

type receiver struct {
	secrets []string
	answer  int
	delay   time.Duration
	// In memory, for an example. A real one keeps them in its database, under a unique key.
	seen sync.Map
}

func main() {
	addr := flag.String("addr", "localhost:8099", "where to listen")
	answer := flag.Int("answer", http.StatusNoContent, "the status to answer with: 503 plays a broken receiver")
	delay := flag.Duration("delay", 0, "how long to wait before answering: 30s plays a dead one")
	flag.Parse()

	secrets := strings.Fields(os.Getenv("WEBHOOK_SECRET"))
	if len(secrets) == 0 {
		log.Fatal("WEBHOOK_SECRET is required: the secret you got with the endpoint, or several with spaces between them")
	}
	r := &receiver{secrets: secrets, answer: *answer, delay: *delay}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhooks", r.receive)
	log.Printf("send webhooks to http://%s/webhooks", *addr)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

func (rc *receiver) receive(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err := signature.Verify(r.Header, body, time.Now(), rc.secrets...); err != nil {
		log.Printf("rejected: %v", err)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	time.Sleep(rc.delay)
	id := r.Header.Get(signature.HeaderID)
	if rc.answer < 200 || rc.answer > 299 {
		log.Printf("verified %s, and answering %d", id, rc.answer)
		w.WriteHeader(rc.answer)
		return
	}
	// A repeat gets a success too, or it would be sent again.
	if _, repeat := rc.seen.LoadOrStore(id, true); repeat {
		log.Printf("repeat   %s: already handled", id)
		w.WriteHeader(rc.answer)
		return
	}
	var event struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	log.Printf("verified %s: %s %s", id, event.Type, event.Data)
	w.WriteHeader(rc.answer)
}
