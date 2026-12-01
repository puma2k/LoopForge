package domain

// NodeAnswerHint tells a chat how to answer a node question. DingTalk does
// not report which message a reply quotes, so it only offers the prefix.
// Producer prefix is always "How to reply:" (botinteraction consumers match it;
// parsers may also accept legacy "回答方式：").
func NodeAnswerHint(channel, chatType string) string {
	hint := `send "Answer: your reply"`
	if chatType == "group" {
		hint = `@me send "Answer: your reply"`
	}
	if channel != BotChannelDingTalk {
		hint += ", or reply by quoting this message"
	}
	return "How to reply: " + hint + ". The answer is submitted to this node and the flow continues."
}
