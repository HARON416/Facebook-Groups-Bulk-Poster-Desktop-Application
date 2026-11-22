package main

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/go-rod/rod/lib/proto"
)

func facebookLoginHTML(body []byte) bool {
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")) {
		return false
	}
	for _, id := range []string{"login_popup_cta_form", "login_form"} {
		if bytes.Contains(body, []byte(`id="`+id+`"`)) || bytes.Contains(body, []byte(`id='`+id+`'`)) {
			return true
		}
	}
	return false
}

func facebookLoginRedirect(target *url.URL) bool {
	return target.Scheme == "https" && target.User == nil && target.Port() == "" &&
		(target.Hostname() == "web.facebook.com" || target.Hostname() == "www.facebook.com" || target.Hostname() == "facebook.com") &&
		(strings.HasPrefix(target.Path, "/login") || strings.HasPrefix(target.Path, "/checkpoint"))
}

// A recovered UI submission is the result for this group, not an extra setup
// post. Never continue with the partially uploaded IDs from the expired session.
func (replay *postReplay) publishGroup(ctx context.Context, body string, images []PostUpload, groupID string, imageProgress func(int), beforeSubmit func(), recoverGroup func(bool) (*postReplay, PostOutcome, bool)) (*postReplay, PostOutcome) {
	photos := make([]string, 0, len(images))
	for index, image := range images {
		if imageProgress != nil {
			imageProgress(index)
		}
		id, outcome := replay.uploadImage(ctx, image)
		if id == "" {
			if ctx.Err() == nil && recoverGroup != nil && !outcome.postingLimited && (outcome.sessionExpired || outcome.stop && outcome.response != "") {
				if fresh, recovered, handled := recoverGroup(outcome.sessionExpired); handled {
					return fresh, recovered
				}
			}
			return replay, outcome
		}
		photos = append(photos, id)
	}
	if err := postingCheckpoint(ctx); err != nil {
		return replay, PostOutcome{State: "failed", Message: "Posting stopped.", stop: true}
	}
	if beforeSubmit != nil {
		beforeSubmit()
	}
	outcome := replay.create(ctx, body, photos, groupID)
	if ctx.Err() == nil && outcome.sessionExpired && recoverGroup != nil {
		if fresh, recovered, handled := recoverGroup(true); handled {
			return fresh, recovered
		}
	}
	return replay, outcome
}

// Called with mu held, after an upload failed or a create request explicitly
// required login. Upload failures have not submitted a post; uncertain create
// outcomes are never routed here. This UI submission counts as this group's
// result and supplies a fresh session/template for the rest of the queue.
func (s *GroupsService) recoverPostingGroup(ctx context.Context, replay *postReplay, group Group, body string, images []PostUpload, key string, force bool) (*postReplay, PostOutcome, bool) {
	failure := func(message string) (*postReplay, PostOutcome, bool) {
		if ctx.Err() != nil {
			message = "Posting stopped."
		}
		return replay, PostOutcome{Group: group, State: "failed", Message: message, stop: true}, true
	}
	if err := postingCheckpoint(ctx); err != nil {
		return failure("Posting stopped.")
	}
	if err := s.ensureBrowserPage(ctx); err != nil {
		return failure(err.Error())
	}
	target, err := facebookGroupURL(group)
	if err != nil {
		return failure(err.Error())
	}
	page := s.page.Context(ctx)
	if err = page.Navigate(target); err != nil {
		return failure("The browser connection was lost. Check Facebook before retrying")
	}
	if _, err = page.Activate(); err != nil {
		return failure("The browser connection was lost. Check Facebook before retrying")
	}
	if err = page.WaitLoad(); err != nil {
		return failure("The browser connection was lost. Check Facebook before retrying")
	}
	if err = page.WaitDOMStable(time.Second, 0); err != nil {
		return failure("The browser connection was lost. Check Facebook before retrying")
	}
	state, err := page.Eval(facebookLoginSelectorScript)
	if err != nil {
		return failure("The browser connection was lost. Check Facebook before retrying")
	}
	if !force && state.Value.Str() != "logged_out" && state.Value.Str() != "login_required" {
		s.closeBrowserConnection()
		return replay, PostOutcome{}, false
	}
	s.setPostEvent("warning", facebookLoginWaitMessage)
	if err = waitForFacebookLogin(ctx, page, s.setPostStatus, s.tryFacebookLogin); err != nil {
		return failure(err.Error())
	}
	cookies, err := s.browser.Context(ctx).GetCookies()
	if err != nil {
		return failure("Could not preserve the Facebook upload session.")
	}
	if browserUser(cookies) != replay.user {
		return failure("The Facebook profile changed. Load groups again.")
	}

	// OpenPostComposer owns mu. Keep the same queue, draft, group and ledger.
	s.mu.Unlock()
	_, err = s.OpenPostComposer(ctx, []string{group.ID}, body, images)
	s.mu.Lock()
	if err != nil {
		return failure(err.Error())
	}
	page = s.page.Context(ctx)
	upload := capturedPhotoUpload{}
	if len(images) > 0 {
		if s.photoUploads == nil {
			return failure("No fresh image upload request was captured.")
		}
		s.photoUploads.mu.Lock()
		for _, entry := range s.photoUploads.requests {
			if entry.User != replay.user {
				err = errFacebookSessionExpired
				break
			}
			if entry.finished {
				if id, _ := parseUploadedPhoto(entry.Response, entry.Status); id == "" {
					err = errors.New("Facebook did not confirm all images. Check the composer.")
					break
				}
				if entry.wire && upload.URL == "" {
					upload = *entry
				}
			}
		}
		s.photoUploads.mu.Unlock()
		if err != nil {
			return failure(err.Error())
		}
		if upload.URL == "" {
			return failure("No fresh image upload request was captured.")
		}
	}
	cookies, err = s.browser.Context(ctx).GetCookies()
	if err != nil || browserUser(cookies) != replay.user {
		return failure("The Facebook profile changed. Load groups again.")
	}
	capture := startPostCapture(ctx, page, group.ID)
	defer capture.stop()
	if capture.startErr != nil {
		return failure(capture.startErr.Error())
	}
	button, err := waitPostSubmit(ctx, page, true)
	if err != nil {
		return failure(err.Error())
	}
	if err = postingCheckpoint(ctx); err != nil {
		return failure("Posting stopped.")
	}
	cookies, err = s.browser.Context(ctx).GetCookies()
	if err != nil || browserUser(cookies) != replay.user {
		return failure("The Facebook profile changed. Load groups again.")
	}
	unknown := PostOutcome{Group: group, State: "unknown", Message: "This post was submitted, but confirmation is uncertain. Check Facebook before retrying.", stop: true}
	s.postLedger[key] = unknown
	if err = button.Click(proto.InputMouseButtonLeft, 1); err != nil {
		return replay, unknown, true
	}
	template, captureErr := capture.wait(ctx, page, s.setPostStatus)
	if template == nil || captureErr != nil {
		// A browser submission may already have reached Facebook. Retain its
		// ledger reservation and never restart the UI for an uncertain result.
		return replay, unknown, true
	}
	if template.User != replay.user {
		unknown.Message = "The Facebook profile changed. Load groups again."
		unknown.response = string(template.Response)
		return replay, unknown, true
	}
	outcome := parsePostResponseForGroup(template.Response, template.Status, group.ID)
	outcome.Group = group
	cookies, err = s.browser.Context(ctx).GetCookies()
	if err != nil {
		s.setPostEvent("error", "The session could not be saved for posting retries and remaining groups.")
		outcome.stop = true
		return replay, outcome, true
	}
	fresh, err := replay.afterLogin(cookies, upload, *template)
	if err != nil {
		s.setPostEvent("error", err.Error())
		outcome.stop = true
		return replay, outcome, true
	}
	capture.stop()
	s.closeBrowserConnection()
	return fresh, outcome, true
}

func (replay *postReplay) afterLogin(cookies []*proto.NetworkCookie, upload capturedPhotoUpload, post capturedPost) (*postReplay, error) {
	if browserUser(cookies) != replay.user || post.User != replay.user || upload.URL != "" && upload.User != replay.user {
		return nil, errors.New("The Facebook profile changed. Load groups again.")
	}
	fresh, err := newPostReplay(cookies, upload, post)
	if err != nil {
		return nil, err
	}
	fresh.allowRewrite, fresh.progress = replay.allowRewrite, replay.progress
	return fresh, nil
}
