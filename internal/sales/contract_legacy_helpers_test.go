package sales

import "strconv"

func objectContainsString(raw any, target string) bool {
	switch typed := raw.(type) {
	case []string:
		for _, item := range typed {
			if item == target {
				return true
			}
		}
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok && text == target {
				return true
			}
		}
	}
	return false
}

func cellVetoedByAdd(veto Object, rowID int64, signature, key string) bool {
	if len(veto) == 0 || key == "" {
		return false
	}
	if objectContainsString(veto["all_keys"], key) {
		return true
	}
	if byID := Obj(veto["by_row_id"]); byID != nil && rowID > 0 {
		if objectContainsString(byID[strconv.FormatInt(rowID, 10)], key) {
			return true
		}
	}
	if forbidden := Obj(veto["forbidden_writes"]); forbidden != nil && rowID > 0 {
		if rowMap := Obj(forbidden[strconv.FormatInt(rowID, 10)]); rowMap != nil && rowMap[key] == true {
			return true
		}
	}
	if bySig := Obj(veto["by_sig"]); bySig != nil && signature != "" {
		if objectContainsString(bySig[signature], key) {
			return true
		}
	}
	return false
}
