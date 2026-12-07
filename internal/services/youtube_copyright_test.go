package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckCopyrightRequiresCompletedProcessingForClear(t *testing.T) {
	cases := []struct {
		name string
		item string
		want string
	}{
		{"missing processing evidence", `{"id":"video-1","status":{},"contentDetails":{}}`, "unknown"},
		{"still processing", `{"id":"video-1","status":{},"processingDetails":{"processingStatus":"processing"},"contentDetails":{}}`, "processing"},
		{"completed and unrestricted", `{"id":"video-1","status":{"privacyStatus":"private"},"processingDetails":{"processingStatus":"succeeded"},"contentDetails":{}}`, "clear"},
		{"copyright claim", `{"id":"video-1","status":{"rejectionReason":"claim"},"processingDetails":{"processingStatus":"succeeded"},"contentDetails":{}}`, "claim"},
		{"regional restriction", `{"id":"video-1","status":{},"processingDetails":{"processingStatus":"succeeded"},"contentDetails":{"regionRestriction":{"blocked":["US"]}}}`, "blocked"},
		{"processing failure", `{"id":"video-1","status":{"failureReason":"processingFailed"},"processingDetails":{"processingStatus":"failed"},"contentDetails":{}}`, "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("id") != "video-1" {
					t.Errorf("video id = %q, want video-1", r.URL.Query().Get("id"))
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[` + tc.item + `]}`))
			}))
			defer server.Close()
			check, err := newTestYouTubeService(server).CheckCopyright(context.Background(), "token", "video-1")
			if err != nil {
				t.Fatalf("CheckCopyright: %v", err)
			}
			if check.Status != tc.want {
				t.Fatalf("status = %q, want %q", check.Status, tc.want)
			}
			if tc.name == "completed and unrestricted" && check.PrivacyStatus != "private" {
				t.Fatalf("privacy_status = %q, want private", check.PrivacyStatus)
			}
		})
	}
}
