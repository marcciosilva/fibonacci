// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package storetest_test

import (
	"testing"

	"github.com/marcciosilva/fibonacci/internal/store"
	"github.com/marcciosilva/fibonacci/internal/store/memory"
	"github.com/marcciosilva/fibonacci/internal/store/storetest"
)

// TestRun runs the suite against the reference implementation, so that changes
// to the suite itself are checked without depending on another package's tests.
func TestRun(t *testing.T) {
	t.Parallel()

	storetest.Run(t, func(*testing.T) store.Store { return memory.New() })
}
