package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The reported response, with private trace IDs and debug links omitted.
const invalidPostParameterResponse = `{"data":{"story_create":null},"errors":[{"allow_user_retry":false,"api_error_code":100,"code":1349016,"description":"Unknown error","is_transient":false,"message":"A server error field_exception occured. Check server logs for details.","path":["story_create"],"requires_reauth":false,"severity":"CRITICAL","summary":"Invalid parameter"}],"extensions":{"is_final":true}}`

// Reproduces the reported confirmation fields; the raw response was not supplied.
const rejectedPostResponse = `{"data":{"story_create":null},"errors":[{"code":4118001,"message":"Post rejected","requires_reauth":false}]}`

func TestRejectedPost4118001Continues(t *testing.T) {
	for _, body := range []string{
		rejectedPostResponse,
		`{"data":{"story_create":null},"errors":[{"code":4118001,"errorSummary":"Post rejected","requires_reauth":false}]}`,
	} {
		outcome := parsePostResponseForGroup([]byte(body), 200, "654763275904715")
		if outcome.State != "failed" || outcome.Code != "4118001" || outcome.stop || needsPostConfirmationRetry(outcome) {
			t.Fatalf("post rejection stopped or retried the queue: %#v", outcome)
		}
		if outcome.response != body || !strings.Contains(outcome.diagnostic, "error code 4118001 · API code missing · requires reauth no") {
			t.Fatalf("rejection details missing: %#v", outcome)
		}
	}
}

func TestRejectedPost4118001PreservesRestrictions(t *testing.T) {
	for _, status := range []int{401, 403, 429} {
		if outcome := parsePostResponse([]byte(rejectedPostResponse), status); !outcome.stop {
			t.Fatalf("HTTP %d restriction overridden: %#v", status, outcome)
		}
	}
	for _, body := range []string{
		strings.Replace(rejectedPostResponse, `"requires_reauth":false`, `"requires_reauth":true`, 1),
		strings.Replace(rejectedPostResponse, `"requires_reauth":false`, `"api_error_code":190`, 1),
		strings.Replace(rejectedPostResponse, `"requires_reauth":false`, `"api_error_code":368`, 1),
		strings.Replace(rejectedPostResponse, `Post rejected`, `We limit how often you can post`, 1),
		`{"errors":[{"code":4118001,"message":"Post rejected"},{"code":190,"message":"Login required"}]}`,
	} {
		if outcome := parsePostResponse([]byte(body), 200); !outcome.stop || !outcome.sessionExpired && !outcome.postingLimited {
			t.Fatalf("account restriction overridden: %#v", outcome)
		}
	}
}

func TestInvalidPostParameterResponse(t *testing.T) {
	outcome := parsePostResponseForGroup([]byte(invalidPostParameterResponse), 200, "target")
	if outcome.State != "failed" || outcome.Code != "1349016" || outcome.stop || !strings.Contains(outcome.Message, "parameter") {
		t.Fatalf("rejection lost its cause or stopped the queue: %#v", outcome)
	}
	if outcome.response != invalidPostParameterResponse || !strings.Contains(outcome.diagnostic, "error code 1349016 · API code 100 · requires reauth no") {
		t.Fatalf("rejection details missing: %#v", outcome)
	}
}

func TestStructuredRejectionRestrictions(t *testing.T) {
	for _, status := range []int{401, 403, 429} {
		if outcome := parsePostResponse([]byte(invalidPostParameterResponse), status); outcome.State != "failed" || !outcome.stop {
			t.Fatalf("HTTP %d restriction overridden by body: %#v", status, outcome)
		}
	}
	for _, body := range []string{
		strings.Replace(invalidPostParameterResponse, `"requires_reauth":false`, `"requires_reauth":true`, 1),
		strings.Replace(invalidPostParameterResponse, `"api_error_code":100`, `"api_error_code":190`, 1),
		strings.Replace(invalidPostParameterResponse, `"api_error_code":100`, `"api_error_code":368`, 1),
		`{"errors":[{"code":999,"summary":"private server detail","message":"private message"}]}`,
	} {
		outcome := parsePostResponse([]byte(body), 200)
		if outcome.State != "failed" || !outcome.stop || outcome.Code == "" || strings.Contains(outcome.Message, "private") {
			t.Fatalf("restriction or unrecognized failure did not stop safely: %#v", outcome)
		}
	}
	localized := `{"errors":[{"summary":"Restriction","description":{"__html":"We limit how often you can post"}}]}`
	if outcome := parsePostResponse([]byte(localized), 200); !outcome.stop || !strings.Contains(outcome.Message, "temporarily limited") {
		t.Fatalf("restriction in description ignored: %#v", outcome)
	}
}

func TestExplicitRejectionIsNotRetriedAndNextGroupCanPost(t *testing.T) {
	for _, body := range []string{
		invalidPostParameterResponse,
		rejectedPostResponse,
		`{"data":{"story_create":null},"errors":[{"code":1357006,"api_error_code":200,"description":{"__html":"We limit how often you can post"}}]}`,
		`{"data":{"story_create":null},"errors":[{"description":"You're at the limit\nfor\tpending   content in this group."}]}`,
	} {
		t.Run(body, func(t *testing.T) { testRejectedPostContinues(t, body) })
	}
}

func testRejectedPostContinues(t *testing.T, rejection string) {
	t.Helper()
	endpoint, _ := url.Parse("https://web.facebook.com/api/graphql/")
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(endpoint, []*http.Cookie{{Name: "c_user", Value: "fixture-user", Path: "/"}})
	attempts := 0
	replay := &postReplay{user: "fixture-user", post: capturedPost{URL: endpoint.String(), Body: postFixtureForm(), Headers: http.Header{}}}
	replay.client = &http.Client{Jar: jar, Transport: diagnosticTransport(func(request *http.Request) (*http.Response, error) {
		attempts++
		body := rejection
		if attempts > 1 {
			body = `{"data":{"story_create":{"post_id":"created","story":{"to":{"id":"next","if_viewer_can_see_pending_post_in_mall":null},"if_viewer_can_learn_more_about_pending_post":null}}}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	first := replay.create(context.Background(), "First\nSecond", []string{"photo"}, "target")
	if attempts != 1 || first.State != "failed" || first.stop {
		t.Fatalf("explicit rejection retried or stopped queue: attempts=%d outcome=%#v", attempts, first)
	}
	second := replay.create(context.Background(), "First\nSecond", []string{"photo"}, "next")
	if attempts != 2 || second.State != "posted" {
		t.Fatalf("next group failed: attempts=%d outcome=%#v", attempts, second)
	}
}

func TestReplayUsesExtensionIDFormats(t *testing.T) {
	var previous int64
	for range 20 {
		form, err := buildReplayPost(postFixtureForm(), "First\nSecond", "target", []string{"photo"})
		if err != nil {
			t.Fatal(err)
		}
		var variables map[string]any
		if err := json.Unmarshal([]byte(form.Get("variables")), &variables); err != nil {
			t.Fatal(err)
		}
		input := record(variables["input"])
		mutation, err := strconv.ParseInt(stringValue(input["client_mutation_id"]), 10, 64)
		if err != nil || mutation <= previous {
			t.Fatalf("mutation ID is not a unique decimal timestamp: %v", input["client_mutation_id"])
		}
		previous = mutation
		session := stringValue(record(input["logging"])["composer_session_id"])
		if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(session) {
			t.Fatalf("composer session is not a UUID v4: %s", session)
		}
	}
}
