// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package memory_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/store"
	"github.com/marcciosilva/fibonacci/internal/store/memory"
	"github.com/marcciosilva/fibonacci/internal/store/storetest"
)

func TestConformance(t *testing.T) {
	t.Parallel()

	storetest.Run(t, func(*testing.T) store.Store { return memory.New() })
}

// TestRangeIsolation checks that appending to a returned slice can't corrupt the
// store, since Range returns a view of the internal slice rather than a copy.
func TestRangeIsolation(t *testing.T) {
	t.Parallel()

	st := memory.New()

	require.NoError(t, st.Append(t.Context(), 0, []string{"0", "1", "1", "2"}))

	view, err := st.Range(t.Context(), 2)
	require.NoError(t, err)

	_ = append(view, "42")

	got, err := st.Range(t.Context(), 4)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "1", "2"}, got)
}
