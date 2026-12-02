package gateway

// /v1/videos —— OpenAI（Sora）形状的异步视频生成端点。
//
// gemini 视频要几十秒到几分钟，同步阻塞一个 HTTP 请求不现实，所以照 OpenAI Sora 那套走异步：
//   POST /v1/videos               建任务，立即返回 {id, status:"queued"}
//   GET  /v1/videos/{id}          轮询状态 queued|in_progress|completed|failed
//   GET  /v1/videos/{id}/content  完成后下 MP4
//   POST /v1/videos/{id}/extend   在原会话中续写
// 底层复用生成链路，直接保留视频字节，由后台任务等待产物。

import (
	"context"
	"errors"
	"sync"
	"time"

	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

type VideoJob struct {
	ID          string  `json:"id"`
	Object      string  `json:"object"`
	Model       string  `json:"model"`
	Status      string  `json:"status"` // queued | in_progress | completed | failed
	CreatedAt   int64   `json:"created_at"`
	Prompt      string  `json:"prompt,omitempty"`
	Size        string  `json:"size"`
	Error       string  `json:"error,omitempty"`
	RemixedFrom string  `json:"remixed_from_video_id,omitempty"`
	Account     string  `json:"account,omitempty"`
	Seconds     float64 `json:"seconds,omitempty"`

	mp4     []byte // 完成后的视频字节，不进 JSON
	mime    string
	session videoSession
}

var (
	videoJobs   = map[string]*VideoJob{}
	videoJobsMu sync.Mutex
)

func putVideoJob(j *VideoJob) {
	videoJobsMu.Lock()
	// 顺手清掉 2 小时前的旧任务，别让内存里越堆越多。
	cutoff := time.Now().Unix() - 2*3600
	for id, old := range videoJobs {
		if old.CreatedAt < cutoff {
			delete(videoJobs, id)
		}
	}
	videoJobs[j.ID] = j
	videoJobsMu.Unlock()
}

func VideoJobByID(id string) *VideoJob {
	videoJobsMu.Lock()
	defer videoJobsMu.Unlock()
	j := videoJobs[id]
	if j == nil {
		return nil
	}
	snapshot := *j
	return &snapshot
}

// StartVideo 创建后台任务并返回初始状态快照。
func StartVideo(prompt, model string) *VideoJob {
	return StartVideoWithInput(prompt, model, "1280x720", nil)
}

// StartVideoWithInput 使用已校验的方向和参考图创建任务。
func StartVideoWithInput(prompt, model, size string, images []pendingUpload) *VideoJob {
	return startVideoJob(prompt, model, size, "", images, nil)
}

func startVideoJob(prompt, model, size, parentID string, images []pendingUpload, parent *videoSession) *VideoJob {
	j := &VideoJob{ID: "video_" + RandHex(16), Object: "video", Model: model, Status: "queued", CreatedAt: time.Now().Unix(), Prompt: prompt, Size: size, RemixedFrom: parentID}
	snapshot := *j
	putVideoJob(j)
	go runVideoJob(j, images, parent)
	return &snapshot
}

// Content 返回状态快照中的视频产物，未完成时字节为空。
func (j *VideoJob) Content() ([]byte, string) { return j.mp4, j.mime }

func runVideoJob(j *VideoJob, images []pendingUpload, parent *videoSession) {
	videoJobsMu.Lock()
	j.Status = "in_progress"
	videoJobsMu.Unlock()

	_, mc, err := ResolveModel(j.Model)
	if err != nil {
		finishVideoJob(j, nil, videoSession{}, err.Error())
		return
	}
	if j.Size == "720x1280" {
		mc.VideoAspect = 17
	}
	video := &videoGeneration{parent: parent}
	res, err := streamGenerateWithFiles(context.Background(), j.Prompt, j.Prompt, mc, images, nil, nil, video)
	if err != nil {
		status := 502
		var quota *gemini.VideoQuotaError
		var limited *pool.RateLimitError
		if errors.As(err, &quota) || errors.As(err, &limited) {
			status = 429
		}
		RecordRequest("videos", j.Model, j.Prompt, "", res, status, err.Error(), false)
		finishVideoJob(j, res, video.result, err.Error())
		return
	}
	if len(res.Artifacts) == 0 {
		RecordRequest("videos", j.Model, j.Prompt, "", res, 502, "no video produced", false)
		finishVideoJob(j, res, video.result, "no video produced")
		return
	}
	RecordRequest("videos", j.Model, j.Prompt, "", res, 200, "", false)
	finishVideoJob(j, res, video.result, "")
}

func finishVideoJob(j *VideoJob, res *gemini.StreamResult, session videoSession, errStr string) {
	videoJobsMu.Lock()
	defer videoJobsMu.Unlock()
	if res != nil {
		j.Account = res.AccountLabel
	}
	if errStr != "" {
		j.Status = "failed"
		j.Error = errStr
		return
	}
	a := res.Artifacts[0]
	j.mp4, j.mime = a.Data, a.Mime
	j.session, j.Seconds = session, gemini.MP4Duration(a.Data)
	if j.mime == "" {
		j.mime = "video/mp4"
	}
	j.Status = "completed"
}
