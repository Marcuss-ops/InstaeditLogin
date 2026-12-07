package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMetadataTranslate429PreservesRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "45")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer srv.Close()

	generator := NewMetadataGenerator("test-key")
	generator.apiURL = srv.URL
	_, err := generator.Translate(context.Background(), TranslateRequest{
		Title: "Source title", Description: "Source description",
		SourceLanguage: "it", TargetLanguage: "es",
	})
	var rateLimit *RateLimitError
	if !errors.As(err, &rateLimit) {
		t.Fatalf("Translate error = %v, want *RateLimitError", err)
	}
	if rateLimit.RetryAfter != 45*time.Second {
		t.Fatalf("RetryAfter = %s, want 45s", rateLimit.RetryAfter)
	}
	classified := ClassifyErrorFor("youtube", "publish", err)
	if classified == nil || classified.Kind != ErrorKindRateLimited || classified.RetryAfter != 45*time.Second {
		t.Fatalf("classification = %+v, want rate limited with 45s retry", classified)
	}
}

func TestMetadataTranslateUnavailableModelSurfacesProviderStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"model not found for account"}`))
	}))
	defer srv.Close()

	generator := NewMetadataGenerator("test-key", WithModel("retired/model"))
	generator.apiURL = srv.URL
	_, err := generator.Translate(context.Background(), TranslateRequest{
		Title: "Source title", Description: "Source description",
		SourceLanguage: "it", TargetLanguage: "es",
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("Translate error = %v, want surfaced provider HTTP 404", err)
	}
	if strings.Contains(err.Error(), "test-key") {
		t.Fatalf("provider error leaked API key: %v", err)
	}
}

func TestMetadataTranslateRejectsEmptyOrUntranslatedOutput(t *testing.T) {
	cases := []struct {
		name, title, description string
	}{
		{name: "empty output"},
		{name: "identical output", title: "Source title", description: "Source description"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content, err := json.Marshal(map[string]string{"title": tc.title, "description": tc.description})
			if err != nil {
				t.Fatal(err)
			}
			response, err := json.Marshal(map[string]any{"choices": []any{
				map[string]any{"message": map[string]string{"content": string(content)}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(response)
			}))
			defer srv.Close()
			generator := NewMetadataGenerator("test-key")
			generator.apiURL = srv.URL
			_, err = generator.Translate(context.Background(), TranslateRequest{
				Title: "Source title", Description: "Source description",
				SourceLanguage: "it", TargetLanguage: "es",
			})
			if !errors.Is(err, ErrNVIDIAResponseInvalid) {
				t.Fatalf("Translate error = %v, want ErrNVIDIAResponseInvalid", err)
			}
		})
	}
}
