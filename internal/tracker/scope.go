package tracker

// issueComment is the shared ownership rule for comment writes: an id must
// appear among the comments read from the given issue before it can be changed.
func issueComment(comments []Comment, id, tracker string) (Comment, error) {
	for _, c := range comments {
		if c.ID == id {
			return c, nil
		}
	}
	return Comment{}, &Error{Kind: KindNotFound, Code: 1, Message: tracker + " comment " + id + " not found"}
}
