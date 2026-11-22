package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/proto"
)

func TestReplaySessionSignals(t *testing.T) {
	for _, body := range []string{
		`{"errors":[{"api_error_code":190}]}`,
		`{"errors":[{"code":102}]}`,
		`{"errors":[{"requires_reauth":true}]}`,
		`<html><form id="login_popup_cta_form" action="/login/device-based/regular/login/"><input name="email"><input name="pass" type="password"></form></html>`,
	} {
		outcome := parsePostResponse([]byte(body), 200)
		if !outcome.sessionExpired || !outcome.stop {
			t.Fatalf("missed expired session: %#v", outcome)
		}
	}
	for _, status := range []int{401, 403} {
		if outcome := parsePostResponse(nil, status); !outcome.sessionExpired {
			t.Fatal("missed HTTP session failure", status)
		}
	}
	if outcome := parsePostResponse([]byte(`{"errors":[{"code":1390008,"api_error_code":368}]}`), 200); outcome.sessionExpired {
		t.Fatal("posting restriction mistaken for logout")
	}
	caption := `{"data":{"story_create":{"post_id":"created","story":{"message":{"text":"<form id=\"login_popup_cta_form\">"}}}}}`
	if outcome := parsePostResponse([]byte(caption), 200); outcome.sessionExpired || outcome.State != "posted" {
		t.Fatal("caption mistaken for login page")
	}
	for _, raw := range []string{"https://web.facebook.com/login/", "https://www.facebook.com/checkpoint/", "https://facebook.com/login/device-based/regular/login/"} {
		u, _ := url.Parse(raw)
		if !facebookLoginRedirect(u) {
			t.Fatal("missed login redirect", raw)
		}
	}
	for _, raw := range []string{"https://example.com/login/", "http://web.facebook.com/login/", "https://web.facebook.com/groups/123/"} {
		u, _ := url.Parse(raw)
		if facebookLoginRedirect(u) {
			t.Fatal("accepted unrelated redirect", raw)
		}
	}
}

func recoveryFixtureReplay(t *testing.T, respond func(*http.Request) (*http.Response, error)) *postReplay {
	t.Helper()
	u, _ := url.Parse("https://web.facebook.com/")
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: "c_user", Value: "fixture-user", Path: "/"}})
	return &postReplay{user: "fixture-user", client: &http.Client{Jar: jar, Transport: diagnosticTransport(respond), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		post:   capturedPost{URL: "https://web.facebook.com/api/graphql/", Body: postFixtureForm(), Headers: http.Header{}},
		upload: capturedPhotoUpload{URL: "https://web.facebook.com/upload", Fields: url.Values{}, Headers: http.Header{}, Files: []photoUploadFile{{Field: "photo"}}}}
}

func TestReplayUploadRecoveryDoesNotSubmitPartialPhotos(t *testing.T) {
	for _, mode := range []string{"http", "html", "cookie", "redirect", "unknown-upload", "unknown-code"} {
		t.Run(mode, func(t *testing.T) {
			uploads, posts, recovered, reservations := 0, 0, 0, 0
			replay := recoveryFixtureReplay(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/upload" {
					posts++
					t.Fatal("API submitted after partial upload")
					return nil, errors.New("unexpected create")
				}
				uploads++
				response := &http.Response{StatusCode: 200, Header: http.Header{}, Request: r}
				if uploads == 1 {
					response.Body = io.NopCloser(strings.NewReader(`{"__ar":1,"payload":{"photoID":"partial-photo"}}`))
					return response, nil
				}
				body := `{"errors":[{"code":190}]}`
				switch mode {
				case "http":
					response.StatusCode = 401
				case "html":
					body = `<form id="login_popup_cta_form"><input name="email"><input name="pass" type="password"></form>`
				case "redirect":
					response.StatusCode = 302
					response.Header.Set("Location", "https://web.facebook.com/login/")
				case "cookie":
					response.Header.Set("Set-Cookie", "c_user=; Max-Age=0; Path=/")
				case "unknown-upload":
					body = `{"payload":{}}`
				case "unknown-code":
					body = `{"errors":[{"code":999,"message":"Upload failed"}]}`
				}
				response.Body = io.NopCloser(strings.NewReader(body))
				return response, nil
			})
			fresh := &postReplay{user: "fixture-user"}
			result, outcome := replay.publishGroup(context.Background(), "First\nSecond", []PostUpload{{Data: fixturePNG}, {Data: fixturePNG}}, "target", nil, func() { reservations++ }, func(force bool) (*postReplay, PostOutcome, bool) {
				recovered++
				if force != (mode != "unknown-upload" && mode != "unknown-code") {
					t.Errorf("force=%v for %s", force, mode)
				}
				return fresh, PostOutcome{State: "pending"}, true
			})
			if uploads != 2 || posts != 0 || recovered != 1 || reservations != 0 || result != fresh || outcome.State != "pending" {
				t.Fatalf("recovery failed: uploads=%d posts=%d recoveries=%d reservations=%d outcome=%#v", uploads, posts, recovered, reservations, outcome)
			}
		})
	}
}

func TestCreateRecoveryOnlyAfterExplicitLoginFailure(t *testing.T) {
	for _, mode := range []string{"login", "unknown", "already-posted", "restriction", "cookie-after-success"} {
		t.Run(mode, func(t *testing.T) {
			calls, recoveries := 0, 0
			replay := recoveryFixtureReplay(t, func(r *http.Request) (*http.Response, error) {
				calls++
				body := `{"errors":[{"requires_reauth":true}]}`
				response := &http.Response{StatusCode: 200, Header: http.Header{}, Request: r}
				switch mode {
				case "unknown":
					body = `{"data":{"story_create":null}}`
				case "already-posted":
					body = alreadyPostedResponse
				case "restriction":
					body = `{"errors":[{"code":1390008,"api_error_code":368}]}`
				case "cookie-after-success":
					body = `{"data":{"story_create":{"post_id":"created"}}}`
					response.Header.Set("Set-Cookie", "c_user=; Max-Age=0; Path=/")
				}
				response.Body = io.NopCloser(strings.NewReader(body))
				return response, nil
			})
			_, outcome := replay.publishGroup(context.Background(), "First\nSecond", nil, "target", nil, nil, func(force bool) (*postReplay, PostOutcome, bool) {
				recoveries++
				if !force {
					t.Fatal("explicit expiry did not force refresh")
				}
				return replay, PostOutcome{State: "posted"}, true
			})
			if mode == "login" {
				if recoveries != 1 || calls != 1 || outcome.State != "posted" {
					t.Fatal("login was not recovered", outcome, calls, recoveries)
				}
			} else if recoveries != 0 {
				t.Fatalf("unsafe UI resubmission for %s", mode)
			}
		})
	}
}

func TestReplaySessionRefreshReplacesTokensAndRejectsAccountChanges(t *testing.T) {
	post := capturedPost{URL: "https://web.facebook.com/api/graphql/", User: "fixture-user", Headers: http.Header{"Cookie": {"c_user=fixture-user"}}, Body: postFixtureForm()}
	upload := capturedPhotoUpload{URL: "https://upload.facebook.com/ajax/react_composer/attachments/photo/upload?fb_dtsg=fresh-token", User: "fixture-user", Headers: http.Header{"Cookie": {"c_user=fixture-user"}}, Files: []photoUploadFile{{Field: "photo"}}}
	cookies := []*proto.NetworkCookie{{Name: "c_user", Value: "fixture-user", Domain: ".facebook.com", Path: "/", Secure: true}}
	replay := &postReplay{user: "fixture-user", allowRewrite: true, post: capturedPost{Body: "stale"}}
	fresh, err := replay.afterLogin(cookies, upload, post)
	if err != nil || fresh.post.Body != post.Body || fresh.upload.URL != upload.URL || !fresh.allowRewrite {
		t.Fatalf("fresh session was not installed: %v", err)
	}
	u, _ := url.Parse(post.URL)
	if cookieUser(cookieHeader(fresh.client.Jar.Cookies(u)).Get("Cookie")) != "fixture-user" {
		t.Fatal("fresh cookies missing")
	}
	post.User = "different-user"
	if _, err := replay.afterLogin(cookies, upload, post); err == nil {
		t.Fatal("different-account post accepted")
	}
	post.User = "fixture-user"
	cookies[0].Value = "different-user"
	if _, err := replay.afterLogin(cookies, upload, post); err == nil {
		t.Fatal("different-account cookies accepted")
	}
}

func TestRecoveryDeclinedKeepsOriginalFailureAndCancellationStops(t *testing.T) {
	replay := recoveryFixtureReplay(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<html>not a login page</html>`)), Request: r}, nil
	})
	recoveries := 0
	_, outcome := replay.publishGroup(context.Background(), "First\nSecond", []PostUpload{{Data: fixturePNG}}, "target", nil, nil, func(force bool) (*postReplay, PostOutcome, bool) { recoveries++; return replay, PostOutcome{}, false })
	if recoveries != 1 || outcome.State != "failed" || !strings.Contains(outcome.response, "not a login page") {
		t.Fatal("original failure lost", outcome)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = replay.publishGroup(ctx, "First\nSecond", []PostUpload{{Data: fixturePNG}}, "target", nil, nil, func(bool) (*postReplay, PostOutcome, bool) {
		t.Fatal("recovery began after stop")
		return replay, PostOutcome{}, false
	})
}
