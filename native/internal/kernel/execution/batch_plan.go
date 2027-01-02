package execution

import "errors"

// PlanBatch plans barriers for one batch of already-resolved registry entries.
// No tool names, argument values, identities, side effects or approval grants
// are inputs. X (excluded) and S (serial/unknown) are strict singletons.
func PlanBatch(in M) (M, error) {
	c, ok := in["classes"].(string)
	if !ok || len(in) != 1 || len(c) > 8192 {
		return nil, errors.New("invalid batch descriptor")
	}
	ends := make([]int, 0, len(c))
	for i := 0; i < len(c); {
		switch c[i] {
		case 'R':
			for i < len(c) && c[i] == 'R' {
				i++
			}
		case 'S', 'X':
			i++
		default:
			return nil, errors.New("invalid batch class")
		}
		ends = append(ends, i)
	}
	return M{"ends": ends}, nil
}
