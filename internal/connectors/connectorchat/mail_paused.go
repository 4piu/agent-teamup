package connectorchat

// OwnMemberReader supplies an immutable observation, never a policy decision
// or a network delivery-fence read.
type OwnMemberReader interface{ OwnMember() Member }

func MailPaused(reader OwnMemberReader) bool { return reader.OwnMember().MailPaused }
