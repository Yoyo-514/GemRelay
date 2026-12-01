package tests

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/pool"
	"gemrelay/internal/storage"
)

func TestVideoExtensionKeepsOriginalAccountExitAndTurn(t *testing.T) {
	u := withVideoUpstream(t)
	original := pool.AccountByID(u.accountID)
	index := 1
	if err := pool.AccountUpdate(original.ID, pool.AccountPatch{AuthUser: &index}); err != nil {
		t.Fatal(err)
	}
	u.base.index = index
	u.files["video"] = videoWithDuration()
	parent := waitVideoJob(t, gateway.StartVideoWithInput("parent", "gemini-video", "720x1280", nil).ID)
	if parent.Status != "completed" || parent.Account != "video" || parent.Seconds != 8 {
		t.Fatalf("parent result: %+v", parent)
	}
	// 常规生成现在会优先考虑新出口和备用账号，续写仍须走父任务实际使用的组合。
	spareProxy, err := pool.ProxyCreate("spare", "http://video-spare.example:8080", 1)
	if err != nil {
		t.Fatal(err)
	}
	strictAccount(t, spareProxy, "spare-video")
	if err := pool.AccountUpdate(original.ID, pool.AccountPatch{ProxyID: &spareProxy}); err != nil {
		t.Fatal(err)
	}
	pool.UpdateAccountCookie(original.ID, original.Cookie+"; __Secure-1PSIDTS=renewed")
	rt := config.Runtime()
	rt.StrictProxyBinding = true
	config.ApplyRuntime(rt)
	previous := parent
	previousRID, previousCandidate := "r_test123", "rc_test123"
	for i, nextRID := range []string{"r_extended1", "r_extended2"} {
		if i == 1 {
			auto := int64(0)
			if err := pool.AccountUpdate(original.ID, pool.AccountPatch{ProxyID: &auto}); err != nil {
				t.Fatal(err)
			}
		}
		nextCandidate := "rc_" + nextRID
		u.raw = videoAckFor("c_test123", nextRID)
		want := append(sampleMP4(), []byte{0, 0, 0, 9, 'f', 'r', 'e', 'e', byte(i)}...)
		u.files["video-"+nextRID] = want
		u.history += "\n" + videoHistoryFor("c_test123", nextRID, nextCandidate, "", videoURL+"-"+nextRID)
		images, err := gateway.PrepareVideoReference("data:image/png;base64,aW1hZ2U=", nil, "")
		if err != nil {
			t.Fatal(err)
		}
		queued, err := gateway.ExtendVideo(previous.ID, "next", images)
		if err != nil || queued.RemixedFrom != previous.ID || queued.Status != "queued" || queued.Size != parent.Size || queued.Model != parent.Model {
			t.Fatalf("invalid child task: %+v, %v", queued, err)
		}
		child := waitVideoJob(t, queued.ID)
		if child.Status != "completed" || child.Account != parent.Account || !strings.Contains(u.submitCookie, "__Secure-1PSIDTS=renewed") || u.submitAuth != "1" || u.uploadAuth != "1" || u.uploads != i+1 {
			t.Fatalf("child=%+v, auth=(%s,%s) uploads=%d", child, u.submitAuth, u.uploadAuth, u.uploads)
		}
		if data, mime := child.Content(); !bytes.Equal(data, want) || mime != "video/mp4" {
			t.Fatalf("expected the child turn MP4, got %d bytes (%s)", len(data), mime)
		}
		ref := []any{"c_test123", previousRID, previousCandidate, nil, nil, nil, nil, nil, nil, ""}
		if !reflect.DeepEqual(u.inner[2], ref) || !reflect.DeepEqual(u.inner[17], []any{[]any{float64(i + 1)}}) || !reflect.DeepEqual(u.inner[55], []any{[]any{float64(17)}}) {
			t.Fatalf("wrong continuation ref=%v turn=%v aspect=%v", u.inner[2], u.inner[17], u.inner[55])
		}
		previous, previousRID, previousCandidate = child, nextRID, nextCandidate
	}
	if got := pool.AccountByID(original.ID).ProxyID; got != 0 {
		t.Fatalf("extension should preserve the cleared account binding, got %d", got)
	}
}

func TestVideoExtensionDoesNotFallbackWhenOriginalExitIsFull(t *testing.T) {
	u := withVideoUpstream(t)
	first := waitVideoJob(t, gateway.StartVideo("parent", "gemini-video").ID)
	account := pool.AccountByID(u.accountID)
	rt := config.Runtime()
	rt.PerIPConcurrent, rt.FallbackDirect = 1, true
	config.ApplyRuntime(rt)
	if _, err := pool.AcquireOriginalExit(account.ProxyID, "http://"+strings.ToLower(t.Name())+".example:8080"); err != nil {
		t.Fatal(err)
	}
	defer pool.ReleaseSlot(account.ProxyID)
	queued, err := gateway.ExtendVideo(first.ID, "next", nil)
	if err != nil {
		t.Fatal(err)
	}
	child := waitVideoJob(t, queued.ID)
	if child.Status != "failed" || !strings.Contains(child.Error, "concurrent limit reached") || u.submissions != 1 {
		t.Fatalf("expected failure on the original exit without falling back: %+v; submits=%d", child, u.submissions)
	}
}

func TestVideoExtensionRejectsChangedIdentityOrOriginalExit(t *testing.T) {
	u := withVideoUpstream(t)
	account := pool.AccountByID(u.accountID)
	parent := waitVideoJob(t, gateway.StartVideo("parent", "gemini-video").ID)
	if parent.Status != "completed" {
		t.Fatalf("parent: %+v", parent)
	}
	expectConflict := func(text string) {
		t.Helper()
		_, err := gateway.ExtendVideo(parent.ID, "next", nil)
		if !errors.Is(err, gateway.ErrVideoCannotExtend) || !strings.Contains(err.Error(), text) || u.submissions != 1 {
			t.Fatalf("expected conflict over %s without a new submission: %v; submits=%d", text, err, u.submissions)
		}
	}
	index := 2
	if err := pool.AccountUpdate(account.ID, pool.AccountPatch{AuthUser: &index}); err != nil {
		t.Fatal(err)
	}
	expectConflict("original account")
	if err := pool.AccountUpdate(account.ID, pool.AccountPatch{AuthUser: &account.AuthUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.DB().Exec(`UPDATE accounts SET cookie=? WHERE id=?`, "SAPISID=another-identity", account.ID); err != nil {
		t.Fatal(err)
	}
	expectConflict("original account")
	if _, err := storage.DB().Exec(`UPDATE accounts SET cookie=? WHERE id=?`, account.Cookie, account.ID); err != nil {
		t.Fatal(err)
	}
	disabled, enabled := false, true
	if err := pool.ProxyUpdate(account.ProxyID, "", "", &disabled, nil); err != nil {
		t.Fatal(err)
	}
	expectConflict("original proxy")
	if err := pool.ProxyUpdate(account.ProxyID, "", "http://video-relocated.example:8080", &enabled, nil); err != nil {
		t.Fatal(err)
	}
	expectConflict("original proxy")
	if err := pool.ProxyDelete(account.ProxyID); err != nil {
		t.Fatal(err)
	}
	expectConflict("original proxy")
}

func TestVideoFailedExtensionHonorsAutoDelete(t *testing.T) {
	u := withVideoUpstream(t)
	first := waitVideoJob(t, gateway.StartVideo("parent", "gemini-video").ID)
	rt := config.Runtime()
	rt.AutoDeleteConversation = true
	config.ApplyRuntime(rt)
	u.raw = videoAckFor("c_test123", "r_refusal")
	u.history = videoHistoryFor("c_test123", "r_refusal", "rc_refusal", "can't generate that video")
	queued, err := gateway.ExtendVideo(first.ID, "next", nil)
	if err != nil {
		t.Fatal(err)
	}
	child := waitVideoJob(t, queued.ID)
	if child.Status != "failed" || !strings.Contains(child.Error, "video_refused") {
		t.Fatalf("child: %+v", child)
	}
	select {
	case req := <-u.deletes:
		if !strings.Contains(req, "c_test123") {
			t.Fatalf("wrong conversation was deleted: %s", req)
		}
	case <-time.After(time.Second):
		t.Fatal("accepted video was not cleaned up after polling failed")
	}
	_, err = gateway.ExtendVideo(first.ID, "next again", nil)
	if !errors.Is(err, gateway.ErrVideoCannotExtend) || !strings.Contains(err.Error(), "not kept") || u.submissions != 2 {
		t.Fatalf("deleted parent must be unusable: %v; submits=%d", err, u.submissions)
	}
}

func TestTemporaryVideoRemainsIneligibleAfterPrivacySettingChanges(t *testing.T) {
	u := withVideoUpstream(t)
	rt := config.Runtime()
	rt.TemporaryChat = true
	config.ApplyRuntime(rt)
	first := waitVideoJob(t, gateway.StartVideo("parent", "gemini-video").ID)
	if first.Status != "completed" || u.inner[45] != float64(1) {
		t.Fatalf("expected temporary video: %+v; privacy=%v", first, u.inner[45])
	}
	rt.TemporaryChat = false
	config.ApplyRuntime(rt)
	if _, err := gateway.ExtendVideo(first.ID, "next", nil); !errors.Is(err, gateway.ErrVideoCannotExtend) || !strings.Contains(err.Error(), "not kept") || u.submissions != 1 {
		t.Fatalf("temporary parent must remain unusable: %v", err)
	}
}

func videoWithDuration() []byte {
	moov := make([]byte, 36)
	binary.BigEndian.PutUint32(moov[0:4], uint32(len(moov)))
	copy(moov[4:8], "moov")
	binary.BigEndian.PutUint32(moov[8:12], 28)
	copy(moov[12:16], "mvhd")
	binary.BigEndian.PutUint32(moov[28:32], 1000)
	binary.BigEndian.PutUint32(moov[32:36], 8000)
	return append(sampleMP4(), moov...)
}
