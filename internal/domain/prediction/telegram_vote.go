package prediction

func (v TelegramVote) validChoice() bool {
	return len(v.OptionIDs) <= 1 && len(v.OptionPersistentIDs) <= 1 &&
		(len(v.OptionPersistentIDs) == 0 || v.OptionPersistentIDs[0] != "")
}

// A known option ID wins over its current position. Only old polls lack a mapping.
func (v TelegramVote) optionIndex(options []Option) (*int, bool) {
	if !v.validChoice() {
		return nil, false
	}
	if len(v.OptionPersistentIDs) == 1 {
		mapped := false
		for i, opt := range options {
			if opt.PersistentID == v.OptionPersistentIDs[0] {
				return &options[i].Index, true
			}
			mapped = mapped || opt.PersistentID != ""
		}
		if mapped || len(v.OptionIDs) == 0 {
			return nil, false
		}
	}
	if len(v.OptionIDs) == 0 {
		return nil, true
	}
	for i, opt := range options {
		if opt.Index == v.OptionIDs[0] {
			return &options[i].Index, true
		}
	}
	return nil, false
}
