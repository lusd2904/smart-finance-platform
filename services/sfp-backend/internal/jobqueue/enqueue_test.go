package jobqueue

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

func TestEnqueuerEnqueueSuccessAndSlowIndex(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	enq := New(rdb, time.FixedZone("CST", 8*3600))
	ctx := context.Background()

	if _, err := enq.Enqueue(ctx, "not_a_real_job", nil); err == nil {
		t.Fatal("unknown job type must be rejected")
	}

	const jobType = "stock_pick_run"
	group := jobspec.GroupFor(jobType)
	job, err := enq.Enqueue(ctx, jobType, map[string]interface{}{"trigger": "manual"})
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}
	if job.JobID == "" || job.Queue != string(group) {
		t.Fatalf("unexpected job metadata: %+v", job)
	}

	qItems, err := mr.List(jobspec.QueueKey(group))
	if err != nil || len(qItems) != 1 || !strings.Contains(qItems[0], job.JobID) {
		t.Fatalf("expected queued item in %s, got %+v err=%v", jobspec.QueueKey(group), qItems, err)
	}
	if mr.HGet(jobspec.ActiveIndexKey(group), job.JobID) != jobType {
		t.Fatal("missing active index entry")
	}
	if mr.HGet(jobspec.SlowIndexKey(group), job.JobID) == "" {
		t.Fatal("missing slow index entry for SlowLLM job")
	}

	ticketRaw, err := mr.Get("sfp:job:ticket:" + job.JobID)
	if err != nil {
		t.Fatalf("missing ticket key: %v", err)
	}
	var ticket map[string]interface{}
	if err := json.Unmarshal([]byte(ticketRaw), &ticket); err != nil {
		t.Fatal(err)
	}
	if ticket["status"] != "queued" || ticket["accepted"] != true {
		t.Fatalf("unexpected ticket payload: %+v", ticket)
	}
}
