package jobs

import (
	"fmt"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
)

type QueueName = jobspec.QueueName

const (
	QueueMarket = jobspec.QueueMarket
	QueueQuant  = jobspec.QueueQuant
	QueueLLM    = jobspec.QueueLLM
)

// NativeGoWorkerTypes are handled by Go workers via Redis; /internal/jobs/run enqueues them.
var NativeGoWorkerTypes = buildNativeGoWorkerTypes()

func buildNativeGoWorkerTypes() map[string]bool {
	out := make(map[string]bool, len(jobspec.JobGroups))
	for k := range jobspec.JobGroups {
		out[k] = true
	}
	return out
}

func GroupFor(jobType string) QueueName {
	return jobspec.GroupFor(jobType)
}

func KnownType(jobType string) bool {
	return jobspec.KnownType(jobType)
}

func QueueKey(q QueueName) string {
	return jobspec.QueueKey(q)
}

func IsDelegatable(jobType string) bool {
	return jobspec.KnownType(jobType)
}

func BridgeLabel(jobType string) string {
	if jobspec.KnownType(jobType) {
		return "redis-go-worker"
	}
	return ""
}

func ValidateType(jobType string) error {
	if !IsDelegatable(jobType) {
		return fmt.Errorf("unknown or non-delegatable job type: %s", jobType)
	}
	return nil
}
