package tests

import (
	"strings"
	"testing"
	"time"

	"gemrelay/internal/gateway"
	"gemrelay/internal/pool"
)

func TestVideoQuotaRefusalReassignsTheJobAndSkipsCoolingIdentity(t *testing.T) {
	u := withVideoUpstream(t)
	first := pool.AccountByID(u.accountID)
	second := strictAccount(t, first.ProxyID, "second-video")
	u.histories = []string{videoHistory("out of video generation quota"), videoHistory("", videoURL)}
	job := waitVideoJob(t, gateway.StartVideo("try the next account", "gemini-video").ID)
	if job.Status != "completed" || job.Account != "second-video" || u.submissions != 2 || u.polls != 2 {
		t.Fatalf("expected one retry on a new account: %+v; submits=%d polls=%d", job, u.submissions, u.polls)
	}
	job = waitVideoJob(t, gateway.StartVideo("another video", "gemini-video").ID)
	if job.Status != "completed" || job.Account != "second-video" || u.submissions != 3 {
		t.Fatalf("cooling identity should be skipped: %+v; submits=%d", job, u.submissions)
	}
	if err := pool.AccountSetStatus(second, "disabled"); err != nil {
		t.Fatal(err)
	}
	if exhausted := gateway.VideoPoolQuotaError(); exhausted == nil || !exhausted.Estimated {
		t.Fatalf("only enabled identity should be cooling: %v", exhausted)
	}
	updatedIndex := 1
	if err := pool.AccountUpdate(first.ID, pool.AccountPatch{AuthUser: &updatedIndex}); err != nil {
		t.Fatal(err)
	}
	job = waitVideoJob(t, gateway.StartVideo("different Google identity", "gemini-video").ID)
	if job.Status != "completed" || job.Account != "video" || u.submitAuth != "1" || u.submissions != 4 {
		t.Fatalf("new identity inherited stale cooldown: %+v; auth=%q submits=%d", job, u.submitAuth, u.submissions)
	}
}

func TestVideoCooldownUsesResetOfRefusedTurn(t *testing.T) {
	u := withVideoUpstream(t)
	reset := time.Now().Add(45 * time.Minute).Unix()
	const refusal = "out of video generation quota"
	other := videoHistoryWithCandidate("c_test123", "r_other", "rc_other", refusal, []any{reset + 3600, 0})
	current := videoHistoryWithCandidate("c_test123", "r_test123", "rc_test123", refusal, []any{reset, 0})
	u.history = other + "\n" + current
	job := waitVideoJob(t, gateway.StartVideo("quota reset", "gemini-video").ID)
	quota := gateway.VideoPoolQuotaError()
	if job.Status != "failed" || u.submissions != 1 || u.polls != 1 || quota == nil || quota.Estimated || quota.ResetAt != reset {
		t.Fatalf("job=%+v submissions=%d polls=%d quota=%+v, want reset %d", job, u.submissions, u.polls, quota, reset)
	}
}

func TestVideoPendingHistoryStopsAtPollBudget(t *testing.T) {
	u := withVideoUpstream(t)
	u.history = videoHistory("video_generation")
	job := waitVideoJob(t, gateway.StartVideo("still pending", "gemini-video").ID)
	if job.Status != "failed" || !strings.Contains(job.Error, "no artifact after 2 history polls") || u.submissions != 1 || u.polls != 2 {
		t.Fatalf("job=%+v submissions=%d polls=%d", job, u.submissions, u.polls)
	}
	if quota := gateway.VideoPoolQuotaError(); quota != nil {
		t.Fatalf("pending timeout cooled the account: %+v", quota)
	}
}

func TestVideoExtensionRecordsQuotaWithoutSwitchingAccounts(t *testing.T) {
	u := withVideoUpstream(t)
	parent := waitVideoJob(t, gateway.StartVideo("parent", "gemini-video").ID)
	strictAccount(t, pool.AccountByID(u.accountID).ProxyID, "spare")
	u.raw = videoAckFor("c_test123", "r_limit")
	u.history = videoHistoryFor("c_test123", "r_limit", "rc_limit", "out of video generation quota")
	queued, err := gateway.ExtendVideo(parent.ID, "next", nil)
	if err != nil {
		t.Fatal(err)
	}
	job := waitVideoJob(t, queued.ID)
	if job.Status != "failed" || job.Account != parent.Account || !strings.Contains(job.Error, "video_quota_exhausted") || u.submissions != 2 {
		t.Fatalf("continuation must retain account on quota failure: %+v; submits=%d", job, u.submissions)
	}
	u.raw, u.history = videoAck(), videoHistory("", videoURL)
	job = waitVideoJob(t, gateway.StartVideo("new video", "gemini-video").ID)
	if job.Status != "completed" || job.Account != "spare" || u.submissions != 3 {
		t.Fatalf("new job should skip the exhausted continuation's account: %+v; submits=%d", job, u.submissions)
	}
}
