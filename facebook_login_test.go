package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
)

func TestLoginStateWithoutBrowser(t *testing.T) {
	state, err := (&GroupsService{}).GetLoginState(context.Background())
	if err != nil || state != "browser_closed" {
		t.Fatalf("state=%q, error=%v", state, err)
	}
}

func TestFacebookLoginSelectorsIntegration(t *testing.T) {
	if !*browserIntegration {
		t.Skip("enable with go test . -args -browser-integration")
	}
	chrome, found := launcher.LookPath()
	if !found {
		t.Fatal("Chrome/Chromium is required")
	}
	service := &GroupsService{profileDir: t.TempDir(), chromePath: chrome, targetURL: "about:blank", headless: true}
	t.Cleanup(func() {
		_ = service.ServiceShutdown()
		time.Sleep(500 * time.Millisecond)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := service.OpenJoinedGroups(ctx); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, class, html, want string
	}{
		{"pasted body marker", "UIPage_LoggedOut Locale_sw_KE", "<p>Ingia</p>", "logged_out"},
		{"pasted login form", "", `<form id="login_form"><input name="email"><input name="pass" type="password"></form>`, "logged_out"},
		{"pasted test id", "", `<div data-testid="royal_login_form">Connexion</div>`, "logged_out"},
		{"login fields in same form", "", `<form><input name="email"><input name="pass" type="password"></form>`, "logged_out"},
		{"login popup overrides authenticated shell", "UIPage_LoggedIn", `<div role="dialog" aria-modal="true"><form id="login_popup_cta_form" action="/login/device-based/regular/login/"><input name="email"><input name="pass" type="password"></form></div><div data-pagelet="CometSettingsDropdownTrigger"></div>`, "logged_out"},
		{"login popup without loaded fields", "UIPage_LoggedIn", `<div role="dialog"><form id="login_popup_cta_form"></form></div>`, "logged_out"},
		{"signed in body", "UIPage_LoggedIn Locale_ar_AR", "<p>مرحبا</p>", "logged_in"},
		{"signed in account control", "", `<div data-pagelet="CometSettingsDropdownTrigger"></div>`, "logged_in"},
		{"signed in shell", "", `<header role="banner"><div data-pagelet="CometNotificationsDropdown"></div><div data-pagelet="CometProfileDropdown"></div></header>`, "logged_in"},
		{"current signed in navigation without pagelets", "_6s5d _71pn system-fonts--body", facebookAccountNavigationFixture, "logged_in"},
		{"login popup overrides current navigation", "", facebookAccountNavigationFixture + `<form id="login_popup_cta_form"><input name="email"><input name="pass" type="password"></form>`, "logged_out"},
		{"verification overrides current navigation", "", facebookAccountNavigationFixture + `<form action="/checkpoint/"></form>`, "login_required"},
		{"hidden navigation is not login evidence", "", `<div hidden>` + facebookAccountNavigationFixture + `</div>`, "checking"},
		{"public avatar alone is not login evidence", "", `<header role="banner"><nav role="navigation"><div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"><svg><image></image></svg></div></nav></header>`, "checking"},
		{"navigation without avatar is not login evidence", "", `<header role="banner"><nav role="navigation"><div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"></div><div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"></div><div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"></div></nav></header>`, "checking"},
		{"logout control", "", `<form action="/logout.php"></form>`, "logged_in"},
		{"verification takes priority", "UIPage_LoggedIn", `<form action="/checkpoint/"></form>`, "login_required"},
		{"logged out takes priority", "UIPage_LoggedOut", `<div data-pagelet="CometSettingsDropdownTrigger"></div>`, "logged_out"},
		{"public page is not signed in", "", `<nav role="navigation"></nav><main role="main"><a href="/groups/123">Group</a></main>`, "checking"},
		{"login words are not evidence", "", "<p>Log in · Logged in · Sign out</p>", "checking"},
		{"unrelated password field", "", `<input type="password" name="pass">`, "checking"},
		{"blank loading page", "", "", "checking"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := service.page.Context(ctx).Eval(`(className, html) => {
                document.body.className = className;
                document.body.innerHTML = html;
            }`, tc.class, tc.html)
			if err != nil {
				t.Fatal(err)
			}
			state, err := service.GetLoginState(ctx)
			if err != nil || state != tc.want {
				t.Fatalf("state=%q, want=%q, error=%v", state, tc.want, err)
			}
		})
	}
	// The attached popup form can exist without a dialog wrapper or generated
	// classes. Wait in the background until positive authenticated UI appears.
	setLoginDOM := func(html string) {
		t.Helper()
		if _, err := service.page.Context(ctx).Eval(`html => { document.body.className = ''; document.body.innerHTML = html; }`, html); err != nil {
			t.Fatal(err)
		}
	}
	setLoginDOM(`<form id="login_popup_cta_form" action="https://web.facebook.com/login/device-based/regular/login/"><input name="email"><input name="pass" type="password"></form>`)
	waitCtx, stopWait := context.WithCancel(ctx)
	defer stopWait()
	progress := make(chan struct{}, 1)
	waiting := make(chan error, 1)
	go func() {
		waiting <- waitForFacebookLogin(waitCtx, service.page, func(string) {
			select {
			case progress <- struct{}{}:
			default:
			}
		})
	}()
	select {
	case <-progress:
	case <-ctx.Done():
		t.Fatal("login wait did not start")
	}
	select {
	case err := <-waiting:
		t.Fatal("login popup did not hold the queue", err)
	default:
	}
	setLoginDOM(`<main>Loading</main>`)
	select {
	case err := <-waiting:
		t.Fatal("removing the form alone resumed posting", err)
	case <-time.After(600 * time.Millisecond):
	}
	setLoginDOM(facebookAccountNavigationFixture)
	select {
	case err := <-waiting:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("login did not resume automatically")
	}
	setLoginDOM(`<form id="login_popup_cta_form"></form>`)
	cancelCtx, cancelWait := context.WithCancel(ctx)
	cancelResult := make(chan error, 1)
	go func() { cancelResult <- waitForFacebookLogin(cancelCtx, service.page, nil) }()
	cancelWait()
	select {
	case err := <-cancelResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("stop was not respected", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("login wait ignored stop")
	}
	// A poll sees the login transition without a second Load groups click.
	if _, err := service.page.Context(ctx).Eval(`() => { document.body.className = 'UIPage_LoggedIn'; document.body.innerHTML = ''; }`); err != nil {
		t.Fatal(err)
	}
	state, err := service.GetLoginState(ctx)
	if err != nil || state != "logged_in" {
		t.Fatalf("login transition: state=%q, error=%v", state, err)
	}
	if err := service.page.Context(ctx).Close(); err != nil {
		t.Fatal(err)
	}
	state, err = service.GetLoginState(ctx)
	if err != nil || state != "browser_closed" {
		t.Fatalf("closed tab: state=%q, error=%v", state, err)
	}
}

// Structural excerpt of the live signed-in header: no legacy body classes,
// pagelets, translated labels, image URLs, or user identifiers.
const facebookAccountNavigationFixture = `<div role="banner"><div role="navigation">
<div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"></div>
<div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"></div>
<div role="button" tabindex="0" aria-haspopup="dialog" aria-expanded="false"><svg><image></image></svg></div>
</div></div>`
