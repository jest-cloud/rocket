package rocket_test

import (
	"testing"

	"github.com/jest-cloud/rocket"
)

// dataOf returns a result's data as plain maps.
func dataOf(t *testing.T, r *rocket.Result) map[string]interface{} {
	t.Helper()
	m, ok := r.Data.(*rocket.OrderedMap)
	if !ok {
		t.Fatalf("result data is %T, want *rocket.OrderedMap", r.Data)
	}
	return m.ToMap()
}

// plainOf converts an executed value (an *OrderedMap) to a plain map.
func plainOf(v interface{}) (map[string]interface{}, bool) {
	m, ok := v.(*rocket.OrderedMap)
	if !ok {
		return nil, false
	}
	return m.ToMap(), true
}
