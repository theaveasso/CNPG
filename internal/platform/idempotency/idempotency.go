package idempotency

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

const (
	KeyHeader      = "Idempotency-Key"
	ReplayedHeader = "Idempotent-Replayed"

	maxKeyLength = 255
)

var (
	ErrKeyRequired = httpx.NewError(http.StatusBadRequest, "idempotency_key_required", "requests need an Idempotency-Key header of 1 to 255 characters, in UTF-8")
	ErrKeyReused   = httpx.NewError(http.StatusUnprocessableEntity, "idempotency_key_reused", "this Idempotency-Key was already used for a different request")
	ErrInProgress  = httpx.NewError(http.StatusConflict, "request_in_progress", "a request with this Idempotency-Key is still in progress, retry later")
)

type Key struct {
	Scope       string
	Value       string
	FingerPrint []byte
}

func NewKey(r *http.Request, scope string, req any) (Key, error) {
	return BuildKey(r.Method, r.URL.Path, scope, r.Header.Get(KeyHeader), req)
}

func BuildKey(method, path, scope, value string, req any) (Key, error) {
	if value == "" || len(value) > maxKeyLength || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return Key{}, ErrKeyRequired
	}
	fp, err := fingerprint(method, path, req)
	if err != nil {
		return Key{}, err
	}
	return Key{Scope: scope, Value: value, FingerPrint: fp}, nil
}

func fingerprint(method, path string, req any) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: %w", err)
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s %s\n", method, path)
	h.Write(body)
	return h.Sum(nil), nil
}

type Response struct {
	Status   int
	Body     []byte
	Replayed bool
}

func NewResponse(status int, v any) (Response, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return Response{}, fmt.Errorf("encode response: %w", err)
	}
	return Response{Status: status, Body: body}, nil
}

func (r Response) Write(w http.ResponseWriter) {
	if r.Replayed {
		w.Header().Set(ReplayedHeader, "true")
	}
	httpx.WriteBody(w, r.Status, r.Body)
}
