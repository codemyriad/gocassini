package operator

import (
	"os"
	"strings"
)

const (
	// envTopicsThreads is the CLI's own thread setting. The CLI inherits the
	// operator's environment, so a value an administrator pinned there
	// reaches it.
	envTopicsThreads = "CASSINI_TOPICS_THREADS"
	// topicsDefaultThreads is the most threads an embed uses when nobody
	// chose a count. It is the CLI's own default.
	topicsDefaultThreads = 4
)

// embedThreads is the thread count to pass `zirmeto-nc topics`, or zero to pass
// none. The administrator's setting comes first, then the CLI's environment
// variable, which the CLI reads by itself. Otherwise it is up to four threads
// within the budget a CPU transcription gets, the host's cores minus the
// reserve left for Nextcloud and Talk: an embed makes way for a recording but
// not for a web request, so without the reserve checking past meetings would
// hold every core of a four-core host, meeting after meeting. When the cores
// cannot be counted the CLI keeps its default.
func (t *topicsService) embedThreads() int {
	if n := t.settings().Threads; n > 0 {
		return n
	}
	if strings.TrimSpace(os.Getenv(envTopicsThreads)) != "" || probeOnlineCPUs() < 1 {
		return 0
	}
	return min(topicsDefaultThreads, resourceLimitsFromEnv().threadBudget())
}
