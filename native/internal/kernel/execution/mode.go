package execution

import "errors"

// DecideApprovalMode selects only the ordinary *mode* response. There is no
// capability handle or persisted grant in this package. "inside" is supplied
// by the host's registered workspace policy, never taken from tool arguments.
func DecideApprovalMode(in M) (M, error) {
	mode, mok := in["mode"].(string)
	tool, tok := in["tool"].(string)
	inside, iok := in["inside"].(bool)
	if !mok || !tok || !iok || len(in) != 3 {
		return nil, errors.New("invalid approval facts")
	}
	passive, smart, pathBound := false, false, false
	switch tool {
	case "data_analyze", "read", "read_document", "ls", "grep", "find", "task_file_read", "task_file_list":
		passive, smart = true, true
	case "task_file_save", "task_file_move":
		smart = true
	case "write", "edit", "move", "rename", "copy", "mkdir", "create_directory", "touch":
		pathBound = true
		smart = inside
	default:
		return nil, errors.New("unrecognized ordinary capability")
	}
	if inside && !pathBound {
		return nil, errors.New("unexpected path fact")
	}
	allow := false
	switch mode {
	case "ask":
		allow = passive
	case "smart", "assist":
		allow = smart
	case "yolo":
		allow = true
	default:
		return nil, errors.New("unrecognized approval mode")
	}
	d := "ask"
	if allow {
		d = "allow"
	}
	return M{"decision": d}, nil
}
