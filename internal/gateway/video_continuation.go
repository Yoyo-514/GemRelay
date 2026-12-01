package gateway

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"gemrelay/internal/cookies"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

var (
	ErrVideoNotFound     = errors.New("video job not found")
	ErrVideoCannotExtend = errors.New("video cannot be extended")
)

type videoCookieIdentity [sha256.Size]byte

type videoSession struct {
	ref       gemini.VideoContinuation
	accountID int64
	authUser  int
	identity  videoCookieIdentity
	proxyID   int64
	proxyURL  string
	kept      bool
}

type videoGeneration struct {
	parent *videoSession
	result videoSession
}

func videoIdentity(cookie string) videoCookieIdentity {
	return sha256.Sum256([]byte(cookies.CookieIdentity(cookie)))
}

func (s *videoSession) account() (*pool.CookieAccount, error) {
	a := pool.AccountByID(s.accountID)
	if a == nil || a.Status != "enabled" || a.AuthUser != s.authUser || videoIdentity(a.Cookie) != s.identity {
		return nil, fmt.Errorf("%w: the original account was disabled, removed, or changed", ErrVideoCannotExtend)
	}
	return a, nil
}

// ExtendVideo 创建继承原模型和方向的续写任务；续写必须在原账号、身份与出口执行。
func ExtendVideo(parentID, prompt string, images []pendingUpload) (*VideoJob, error) {
	parent := VideoJobByID(parentID)
	if parent == nil {
		return nil, ErrVideoNotFound
	}
	if parent.Status != "completed" {
		return nil, fmt.Errorf("%w: parent video is %s; only completed videos can be extended", ErrVideoCannotExtend, parent.Status)
	}
	s := parent.session
	if !s.kept {
		return nil, fmt.Errorf("%w: parent video's conversation was not kept upstream", ErrVideoCannotExtend)
	}
	if s.accountID == 0 || s.ref.CID == "" || s.ref.RID == "" || s.ref.RCID == "" {
		return nil, fmt.Errorf("%w: parent video has no conversation reference to continue", ErrVideoCannotExtend)
	}
	if _, err := s.account(); err != nil {
		return nil, err
	}
	if err := pool.CheckOriginalExit(s.proxyID, s.proxyURL); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrVideoCannotExtend, err)
	}
	return startVideoJob(prompt, parent.Model, parent.Size, parent.ID, images, &s), nil
}

func invalidateVideoSession(accountID int64, authUser int, cid string) {
	videoJobsMu.Lock()
	defer videoJobsMu.Unlock()
	for _, j := range videoJobs {
		if j.session.accountID == accountID && j.session.authUser == authUser && j.session.ref.CID == cid {
			j.session.kept = false
		}
	}
}
