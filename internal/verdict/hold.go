package verdict

// Held returns the active explicit landing hold. Pushing alone does not end
// it: a verdict for another head, or ReleaseHold, must answer the held review.
// Holds are local orchestration state; report recovery never creates one.
func Held(list []Record) (Record, bool) {
	for i := len(list) - 1; i >= 0; i-- {
		if !list[i].Hold {
			continue
		}
		for _, later := range list[i+1:] {
			if later.Sha != "" && !AtHead(list[i], later.Sha) {
				return Record{}, false
			}
		}
		return list[i], true
	}
	return Record{}, false
}

// ReleaseHold clears branch's explicit hold without changing any verdict or
// finding. A FAIL or blocking finding therefore still blocks after release.
func ReleaseHold(root, key string) (changed bool, err error) {
	err = update(root, func(s *Store) {
		list := s.Branches[key]
		for i := range list {
			if list[i].Hold {
				changed = true
				list[i].Hold = false
			}
		}
	})
	return
}
