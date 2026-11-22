package main

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// Reported response, with trace IDs, request IDs and debug links omitted.
const alreadyPostedResponse = `{"data":{"story_create":null},"errors":[{"allow_user_retry":false,"api_error_code":100,"code":1366051,"description":"These photos were already posted.","description_raw":"These photos were already posted.","is_not_critical":true,"is_silent":true,"is_transient":false,"message":"A server error field_exception occured. Check server logs for details.","path":["story_create"],"requires_reauth":false,"severity":"CRITICAL","summary":"Already Posted"}],"extensions":{"is_final":true}}`

func TestAlreadyPostedIsUnconfirmedWithoutRetry(t *testing.T) {
	outcome := parsePostResponseForGroup([]byte(alreadyPostedResponse), 200, "375542433110979")
	if outcome.State != "unknown" || outcome.stop || outcome.Code != "1366051" || !outcome.alreadyPosted || needsPostConfirmationRetry(outcome) {
		t.Fatalf("already-posted response misclassified: %#v", outcome)
	}
	if outcome.PostID != "" || outcome.URL != "" || outcome.Message != alreadyPostedMessage || outcome.response != alreadyPostedResponse {
		t.Fatalf("response context lost or publication invented: %#v", outcome)
	}
	s := &GroupsService{}
	s.recordOutcome(outcome)
	logs := s.GetPostingLogs(1, 50).Entries
	entry := logs[len(logs)-1]
	if entry.Level != "warning" || entry.Outcome != "unknown" || !entry.HasResponse || !strings.Contains(entry.Diagnostic, "error code 1366051") {
		t.Fatalf("duplicate result logged as a rejection: %#v", entry)
	}
}

func TestAlreadyPostedStopsConfirmationRetriesAndAllowsNextGroup(t *testing.T) {
	for _, firstUnconfirmed := range []bool{false, true} {
		endpoint, _ := url.Parse("https://web.facebook.com/api/graphql/")
		jar, _ := cookiejar.New(nil)
		jar.SetCookies(endpoint, []*http.Cookie{{Name: "c_user", Value: "fixture-user", Path: "/"}})
		attempts, retries := 0, 0
		replay := &postReplay{user: "fixture-user", post: capturedPost{URL: endpoint.String(), Body: postFixtureForm(), Headers: http.Header{}}, progress: func(string) { retries++ }}
		replay.client = &http.Client{Jar: jar, Transport: diagnosticTransport(func(request *http.Request) (*http.Response, error) {
			attempts++
			body := alreadyPostedResponse
			if firstUnconfirmed && attempts == 1 {
				body = `{"data":{"story_create":null}}`
			}
			if attempts > 2 || !firstUnconfirmed && attempts > 1 {
				body = `{"data":{"story_create":{"post_id":"new-post","story":{"to":{"id":"next","if_viewer_can_see_pending_post_in_mall":null},"if_viewer_can_learn_more_about_pending_post":null}}}}`
			}
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
		})}
		outcome := replay.create(context.Background(), "First\nSecond", []string{"photo"}, "target")
		expected := 1
		if firstUnconfirmed {
			expected = 2
		}
		if attempts != expected || retries != expected-1 || outcome.stop || !outcome.alreadyPosted {
			t.Fatalf("already-posted signal caused more requests: attempts=%d retries=%d outcome=%#v", attempts, retries, outcome)
		}
		if next := replay.create(context.Background(), "First\nSecond", []string{"new-photo"}, "next"); next.State != "posted" || attempts != expected+1 {
			t.Fatalf("next group did not proceed: %#v", next)
		}
	}
}

func TestAlreadyPostedRemainsInLedgerAcrossQueueStarts(t *testing.T) {
	images := []PostUpload{{Name: "image.png", Data: fixturePNG}}
	key := "fixture-user:" + draftFingerprint("Draft", images) + ":group"
	outcome := parsePostResponseForGroup([]byte(alreadyPostedResponse), 200, "group")
	outcome.Group = Group{ID: "group", Name: "KANGEMI RESIDENTS"}
	s := &GroupsService{settingsPath: filepath.Join(t.TempDir(), "settings.json"), groupsLoad: &groupsLoad{user: "fixture-user"}, postLedger: map[string]PostOutcome{key: outcome}}
	status, err := s.PublishPost(context.Background(), []string{"group"}, "Draft", images)
	if err != nil || s.browser != nil || len(status.Results) != 1 || status.Results[0].Message != alreadyPostedMessage {
		t.Fatalf("queue restart lost duplicate guard: %#v %v", status, err)
	}
}

func TestAlreadyPostedDoesNotOverrideAccountRestrictions(t *testing.T) {
	for _, body := range []string{
		strings.Replace(alreadyPostedResponse, `"requires_reauth":false`, `"requires_reauth":true`, 1),
		strings.Replace(alreadyPostedResponse, `"api_error_code":100`, `"api_error_code":368`, 1),
	} {
		if outcome := parsePostResponse([]byte(body), 200); !outcome.stop || outcome.alreadyPosted {
			t.Fatalf("account restriction ignored: %#v", outcome)
		}
	}
	body := strings.Replace(alreadyPostedResponse, `"story_create":null`, `"story_create":{"post_id":"ambiguous"}`, 1)
	for _, status := range []int{401, 403, 429} {
		if outcome := parsePostResponse([]byte(body), status); !outcome.stop || outcome.alreadyPosted {
			t.Fatalf("HTTP restriction overridden by duplicate data: %#v", outcome)
		}
	}
	if outcome := parsePostResponse([]byte(body), 200); needsPostConfirmationRetry(outcome) || !outcome.alreadyPosted {
		t.Fatalf("mixed duplicate response caused retry: %#v", outcome)
	}
	caption := `{"data":{"story_create":{"post_id":"created","story":{"message":{"text":"These photos were already posted.","code":1366051}}}}}`
	if outcome := parsePostResponse([]byte(caption), 200); outcome.State != "posted" || outcome.alreadyPosted {
		t.Fatalf("caption caused duplicate classification: %#v", outcome)
	}
}
