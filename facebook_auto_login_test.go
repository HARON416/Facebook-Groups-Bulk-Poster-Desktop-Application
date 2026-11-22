package main

import (
	"context"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
)

func TestFacebookAutomaticLoginBrowserIntegration(t *testing.T) {
	if !*browserIntegration {
		t.Skip("enable with -browser-integration")
	}
	chrome, found := launcher.LookPath()
	if !found {
		t.Fatal("Chrome required")
	}
	s := &GroupsService{profileDir: t.TempDir(), chromePath: chrome, headless: true}
	t.Cleanup(func() { _ = s.ServiceShutdown(); time.Sleep(500 * time.Millisecond) })
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	s.mu.Lock()
	err := s.ensureBrowserPage(ctx)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var posts, reads atomic.Int32
	s.loginCredentials = func() (facebookCredentials, error) {
		reads.Add(1)
		return facebookCredentials{username: "fixture@example.com", password: "fixture-password", revision: "revision-1"}, nil
	}
	loginHTML := `<form id="login_popup_cta_form" action="/login/device-based/regular/login/" method="post"><input name="email"><input name="pass" type="password"><input name="lsd" type="hidden" value="keep-token"><input type="submit" hidden></form>`
	router := s.page.HijackRequests()
	if err = router.Add("*", "", func(h *rod.Hijack) {
		if h.Request.Type() != "Document" {
			h.Response.SetBody("")
			return
		}
		body := loginHTML
		if h.Request.Method() == "POST" {
			posts.Add(1)
			form, _ := url.ParseQuery(h.Request.Body())
			if form.Get("email") != "fixture@example.com" || form.Get("pass") != "fixture-password" || form.Get("lsd") != "keep-token" {
				t.Error("login form fields were not preserved")
			}
			body = `<form action="/checkpoint/" method="post"><input name="approvals_code" value=""><button type="button" id="verify" onclick="location.href='/signed-in'">Verify</button></form>`
		}
		if h.Request.URL().Path == "/signed-in" {
			body = `<body class="UIPage_LoggedIn">Signed in</body>`
		}
		h.Response.SetHeader("Content-Type", "text/html").SetBody(body)
	}); err != nil {
		t.Fatal(err)
	}
	go router.Run()
	defer router.Stop()
	navigate := func(target string) {
		t.Helper()
		if err := s.page.Context(ctx).Navigate(target); err != nil {
			t.Fatal(err)
		}
		if err := s.page.Context(ctx).WaitLoad(); err != nil {
			t.Fatal(err)
		}
	}
	await := func(predicate string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for {
			result, err := s.page.Context(ctx).Eval(predicate)
			if err == nil && result.Value.Bool() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("login fixture did not settle")
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	navigate("https://web.facebook.com/login/")
	s.tryFacebookLogin(ctx, s.page)
	await(`() => !!document.querySelector('input[name="approvals_code"]')`)
	if posts.Load() != 1 {
		t.Fatal("login form did not submit exactly once")
	}
	for range 3 {
		s.tryFacebookLogin(ctx, s.page)
	}
	if posts.Load() != 1 {
		t.Fatal("2FA triggered another password submission")
	}
	result, err := s.page.Context(ctx).Eval(`() => document.querySelector('input[name="approvals_code"]').value`)
	if err != nil || result.Value.Str() != "" {
		t.Fatal("2FA field was modified", err)
	}
	done := make(chan error, 1)
	go func() { done <- waitForFacebookLogin(ctx, s.page, nil, s.tryFacebookLogin) }()
	select {
	case err := <-done:
		t.Fatal("2FA wait ended early", err)
	case <-time.After(600 * time.Millisecond):
	}
	if _, err = s.page.Context(ctx).Eval(`() => document.querySelector('#verify').click()`); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("2FA completion did not resume")
	}
	// A rejected attempt must not keep resubmitting after a new login document.
	navigate("https://web.facebook.com/login/")
	s.tryFacebookLogin(ctx, s.page)
	await(`() => !!document.querySelector('input[name="approvals_code"]')`)
	navigate("https://web.facebook.com/login/")
	for range 3 {
		s.tryFacebookLogin(ctx, s.page)
	}
	if posts.Load() != 2 {
		t.Fatal("saved password was retried within the same login cycle")
	}
	// A changed form action or an external page must never receive a password.
	before := reads.Load()
	if _, err = s.page.Context(ctx).Eval(`() => document.forms[0].action='https://example.com/login/'`); err != nil {
		t.Fatal(err)
	}
	s.tryFacebookLogin(ctx, s.page)
	if reads.Load() != before {
		t.Fatal("credentials loaded for a foreign form action")
	}
	navigate("https://example.com/login/")
	if _, err = s.page.Context(ctx).Eval(`() => { window.URL=function(){return {protocol:'https:',hostname:'web.facebook.com',pathname:'/login/',username:'',password:'',port:''};}; }`); err != nil {
		t.Fatal(err)
	}
	s.tryFacebookLogin(ctx, s.page)
	if reads.Load() != before || posts.Load() != 2 {
		t.Fatal("credentials used on an external page")
	}
	result, err = s.page.Context(ctx).Eval(`() => [...document.querySelectorAll('input')].map(input=>input.value).join(' ')`)
	if err != nil || strings.Contains(result.Value.Str(), "fixture-password") {
		t.Fatal("external page received password", err)
	}
}
