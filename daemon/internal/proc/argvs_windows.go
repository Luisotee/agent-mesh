//go:build windows

package proc

// Argvs is the argument vector of every process the table lists.
func Argvs() [][]string {
	table, err := Table()
	if err != nil {
		return nil
	}
	out := make([][]string, 0, len(table))
	for _, p := range table {
		if len(p.Argv) > 0 {
			out = append(out, p.Argv)
		}
	}
	return out
}
