package operator

// The values of topic_suggestion.state, topic_verdict.verdict and
// topic_verdict.source. Queries pass them as arguments where they already
// take some; a constant query string shared between queries keeps the
// literal.
const (
	// A suggestion waits for someone to decide it.
	topicSuggestionPending = "pending"
	// Someone confirmed or rejected it: topic_verdict holds the decision.
	topicSuggestionDecided = "decided"
	// It no longer stands: the topic changed or went, the meeting was
	// checked again, or the tag was put on the meeting another way.
	topicSuggestionWithdrawn = "withdrawn"

	topicVerdictConfirmed = "confirmed"
	topicVerdictRejected  = "rejected"

	// A person decided the suggestion in review.
	topicVerdictSourceReview = "review"
	// The meeting carries the topic's tag, put there another way than by
	// confirming the suggestion.
	topicVerdictSourceDirect = "direct"
	// A rejection copied from a topic merged into this one.
	topicVerdictSourceMerge = "merge"
)
