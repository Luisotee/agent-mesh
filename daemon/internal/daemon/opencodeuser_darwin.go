package daemon

import "context"

// userOpenCodeOther is nothing here: the user's OpenCode reads only the native config.
func userOpenCodeOther(context.Context) ([]string, error) { return nil, nil }
