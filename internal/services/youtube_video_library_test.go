package services

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestListPrivateVideosIncludesProcessingAndExcludesOtherPrivacy(t *testing.T) {
	service := &YouTubeOAuthService{httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/channels"):
			body = `{"items":[{"id":"UC1","contentDetails":{"relatedPlaylists":{"uploads":"UU1"}}}]}`
		case strings.Contains(req.URL.Path, "/playlistItems"):
			body = `{"items":[{"contentDetails":{"videoId":"private-ok"}},{"contentDetails":{"videoId":"private-processing"}},{"contentDetails":{"videoId":"unlisted"}}]}`
		case strings.Contains(req.URL.Path, "/videos"):
			body = `{"items":[{"id":"private-ok","snippet":{"channelId":"UC1"},"status":{"privacyStatus":"private","uploadStatus":"processed"}},{"id":"private-processing","snippet":{"channelId":"UC1"},"status":{"privacyStatus":"private","uploadStatus":"uploaded"}},{"id":"unlisted","snippet":{"channelId":"UC1"},"status":{"privacyStatus":"unlisted","uploadStatus":"processed"}}]}`
		default:
			t.Fatalf("unexpected YouTube API path %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}}
	page, err := service.ListPrivateVideos(context.Background(), "access", "UC1", "")
	if err != nil {
		t.Fatalf("ListPrivateVideos: %v", err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != "private-ok" || page.Items[1].ID != "private-processing" {
		t.Fatalf("private inventory = %+v", page.Items)
	}
}
