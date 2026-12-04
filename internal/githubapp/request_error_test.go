package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRequestErrorsKeepOperationStatusAndBackoffWithoutPrivateContext(t *testing.T) {
	for _, status := range []int{404, 422, 403, 429, 503, 200} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			client := &Client{origin: "https://api.github.com", http: &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": []string{"120"}}, Body: io.NopCloser(strings.NewReader(`{"message":"secondary rate limit SECRET_BODY https://signed.invalid/?key=SIGNED"}`))}, nil
			})}}
			var result struct {
				Number int `json:"message"`
			}
			err := client.request(context.Background(), "GET", "/repos/private-owner/private-repo/commits/private-revision/check-runs?signature=SIGNED", "SECRET_TOKEN", nil, &result)
			if err == nil || !strings.Contains(err.Error(), "GET") || !strings.Contains(err.Error(), "check-runs") || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Fatal("missing operation/status", err)
			}
			for _, secret := range []string{"private-owner", "private-repo", "private-revision", "SIGNED", "SECRET", "signed.invalid", "Authorization"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("private request data rendered")
				}
			}
			var detail *RequestError
			if !errors.As(fmt.Errorf("outer: %w", err), &detail) || detail.Status != status {
				t.Fatal("request context not wrapped")
			}
			if status != 200 && !errors.Is(errors.Join(errors.New("other"), err), HTTPError(status)) {
				t.Fatal("status classification changed", err)
			}
			until := RetryAt(fmt.Errorf("outer: %w", err))
			if (status == 403 || status == 429) != !until.IsZero() {
				t.Fatal("provider backoff classification changed", err, until)
			}
		})
	}
}

func TestRequestTransportCauseIsWrappedButNotRendered(t *testing.T) {
	client := &Client{origin: "https://api.github.com", http: &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("SECRET_SIGNED_URL: %w", context.DeadlineExceeded)
	})}}
	err := client.request(context.Background(), "GET", "/repos/private-owner/private-repo/actions/runs/7?token=SECRET", "SECRET_TOKEN", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "private-owner") || !strings.Contains(err.Error(), "workflow-runs") {
		t.Fatal("transport cause lost or exposed", err)
	}
}

func TestArtifactDownloadStatusContextAndRateLimitArePreserved(t *testing.T) {
	for _, status := range []int{404, 429} {
		client := &Client{config: Config{Repository: "example-org/site"}, origin: "https://api.github.com", managementTokens: map[string]cachedManagementToken{"priority-queue": {Value: "SECRET_TOKEN", Expires: time.Now().Add(time.Hour)}}, http: &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": []string{"120"}}, Body: io.NopCloser(strings.NewReader(`{"message":"SECRET_BODY"}`))}, nil
		})}}
		_, err := client.QueueArtifact(context.Background(), 7, "sha256:"+strings.Repeat("a", 64))
		if !errors.Is(err, HTTPError(status)) || !strings.Contains(err.Error(), "artifacts") || strings.Contains(err.Error(), "SECRET") || (status == 429) != !RetryAt(err).IsZero() {
			t.Fatal("artifact API error lost its classification", err)
		}
	}
}
