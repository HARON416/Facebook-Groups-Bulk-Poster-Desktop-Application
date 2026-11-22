package main

import (
	"context"
	"github.com/go-rod/rod"
)

// Use form structure and trusted HTTPS origins, never translated labels. The
// probe and submit share the same checks; a checkpoint is always user-handled.
const facebookAutoLoginScript = `(username, password, submit) => {
  const trusted = url => url.protocol === 'https:' && !url.username && !url.password && !url.port &&
    ['web.facebook.com', 'www.facebook.com', 'facebook.com'].includes(url.hostname);
  if (location.protocol !== 'https:' || location.port || !['web.facebook.com', 'www.facebook.com', 'facebook.com'].includes(location.hostname) || document.querySelector('form[action*="/checkpoint"], #checkpointSubmitButton, input[name="approvals_code"], input[name="recovery_code"]')) return false;
  const visible = el => el && !el.disabled && !el.readOnly && el.getClientRects().length && getComputedStyle(el).visibility !== 'hidden' && !el.closest('[hidden], [aria-hidden="true"]');
  const forms = [...document.forms].filter(form => {
    const target = new URL(form.action, location.href);
    return trusted(target) && /^\/login(?:\/|\.php|$)/.test(target.pathname) && form.method.toLowerCase() === 'post' &&
      visible(form.querySelector('input[name="email"]')) && visible(form.querySelector('input[name="pass"][type="password"]'));
  });
  if (forms.length !== 1) return false;
  if (!submit) return true;
  const form = forms[0];
  const set = (input, value) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, value);
    input.dispatchEvent(new Event('input', {bubbles:true}));
    input.dispatchEvent(new Event('change', {bubbles:true}));
  };
  set(form.querySelector('input[name="email"]'), username);
  set(form.querySelector('input[name="pass"][type="password"]'), password);
  form.requestSubmit();
  return true;
}`

// No passwords return to the webview or logs. One attempt per credential
// revision/logout cycle avoids repeatedly submitting a rejected password.
func (s *GroupsService) tryFacebookLogin(ctx context.Context, page *rod.Page) {
	if ctx.Err() != nil || s.loginCredentials == nil {
		return
	}
	state, err := page.Context(ctx).Eval(facebookLoginSelectorScript)
	if err != nil {
		return
	}
	if state.Value.Str() == "logged_in" {
		s.loginMu.Lock()
		s.loginAttempt = ""
		s.loginMu.Unlock()
		return
	}
	if state.Value.Str() != "logged_out" {
		return
	}
	ready, err := page.Context(ctx).Eval(facebookAutoLoginScript, "", "", false)
	if err != nil || !ready.Value.Bool() {
		return
	}
	s.loginMu.Lock()
	if s.loginAttempt == "unavailable" {
		s.loginMu.Unlock()
		return
	}
	credentials, err := s.loginCredentials()
	if err != nil {
		s.loginAttempt = "unavailable"
		s.loginMu.Unlock()
		return
	}
	if credentials.username == "" || credentials.password == "" || s.loginAttempt == credentials.revision {
		s.loginMu.Unlock()
		return
	}
	s.loginAttempt = credentials.revision
	s.loginMu.Unlock()
	// Errors are deliberately not logged: browser errors can echo script args.
	_, _ = page.Context(ctx).Eval(facebookAutoLoginScript, credentials.username, credentials.password, true)
}
