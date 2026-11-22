package main

import (
	"strings"
	"testing"
)

func TestPendingGroupLimitMatchesExtension(t *testing.T) {
	tests := []struct{ name, body string }{
		{"code only", `{"errors":[{"code":1357006,"api_error_code":200}]}`},
		{"localized", `{"errors":[{"code":1357006,"summary":"Limite atteinte"}]}`},
		{"description", `{"errors":[{"description":"You're at the limit for pending content in this group."}]}`},
		{"description HTML object", `{"errors":[{"description":{"__html":"You're at the limit for pending content in this group."}}]}`},
		{"description raw", `{"errors":[{"description_raw":"You're at the limit for pending content in this group."}]}`},
		{"description HTML", `{"errors":[{"description_html":"You're at the limit for pending content in this group."}]}`},
		{"whitespace", `{"errors":[{"message":"You're at the limit\nfor\tpending   content in this group."}]}`},
		{"unicode whitespace", `{"errors":[{"message":"You're at the limit\u00a0for pending content in this group."}]}`},
		{"generic wording with group code", `{"errors":[{"code":1357006,"description":"We limit how often you can post."}]}`},
		{"nested generic wording with group code", `{"errors":[{"code":1357006,"description":{"__html":"We limit how often you can post."}}]}`},
		{"group text and generic wording", `{"errors":[{"summary":"Posting limit","description":"You're at the limit for pending content in this group."}]}`},
		{"UI alert", `{"errorSummary":"You're at the limit\nfor pending content in this group."}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outcome := parsePostResponseForGroup([]byte(test.body), 200, "target")
			if outcome.State != "failed" || outcome.stop || outcome.Message != pendingGroupLimitMessage {
				t.Fatalf("group quota should fail only this group: %#v", outcome)
			}
		})
	}
}

func TestExplicitRestrictionsOverrideGroupLimit(t *testing.T) {
	for _, body := range []string{
		`{"errors":[{"code":1357006,"api_error_code":368}]}`,
		`{"errors":[{"code":1357006,"requires_reauth":true}]}`,
		`{"errors":[{"code":1357006},{"code":1390008}]}`,
		`{"errors":[{"code":190},{"code":1357006}]}`,
		`{"errors":[{"code":1357006},{"api_error_code":102}]}`,
	} {
		outcome := parsePostResponse([]byte(body), 200)
		if outcome.State != "failed" || !outcome.stop {
			t.Fatalf("explicit account/session restriction ignored: %#v", outcome)
		}
	}
}

func TestCaptionCannotTriggerGroupQuota(t *testing.T) {
	body := `{"data":{"story_create":{"post_id":"123","story":{"to":{"id":"target","if_viewer_can_see_pending_post_in_mall":null},"if_viewer_can_learn_more_about_pending_post":null,"message":{"text":"You're at the limit for pending content in this group.","code":1357006}}}}}`
	outcome := parsePostResponseForGroup([]byte(body), 200, "target")
	if outcome.State != "posted" || outcome.stop || strings.Contains(outcome.Message, "limit") {
		t.Fatalf("caption misclassified as quota error: %#v", outcome)
	}
}
