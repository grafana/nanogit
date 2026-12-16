package nanogit

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScopeDirs(t *testing.T) {
	tests := []struct {
		name    string
		include []string
		exclude []string
		want    []string
	}{
		{name: "single directory", include: []string{"pkg/api/**"}, want: []string{"pkg/api"}},
		{name: "sorted and deduplicated", include: []string{"web/**", "docs/**", "web/**"}, want: []string{"docs", "web"}},
		{name: "nested directory folded into its parent", include: []string{"pkg/api/v1/**", "pkg/**"}, want: []string{"pkg"}},
		{name: "sibling with a shared name prefix kept", include: []string{"pkg/**", "pkg-extra/**"}, want: []string{"pkg", "pkg-extra"}},
		{name: "no include patterns"},
		{name: "exclude patterns need the full listing", include: []string{"pkg/**"}, exclude: []string{"pkg/vendor/**"}},
		{name: "pattern that matches at any depth", include: []string{"**/testdata/**"}},
		{name: "file glob", include: []string{"pkg/**", "*.md"}},
		{name: "wildcard inside the directory", include: []string{"pkg/*/api/**"}},
		{name: "everything", include: []string{"**"}},
		{name: "unsafe directory", include: []string{"../outside/**"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, scopeDirs(tt.include, tt.exclude))
		})
	}
}
