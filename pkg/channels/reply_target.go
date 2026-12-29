package channels

// ReplyTargetForChunk returns the reply target to attach to a chunk of a split
// message. Only the first chunk carries the reply target; later chunks return
// an empty string so they do not quote the triggering message again.
func ReplyTargetForChunk(replyToMessageID string, chunkIndex int) string {
	if chunkIndex > 0 {
		return ""
	}
	return replyToMessageID
}
