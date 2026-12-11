// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package service

// SetCompute replaces the function that computes terms, so tests can observe
// how many computations run at once.
func (s *Service) SetCompute(compute func(prefix []string, n int) ([]string, error)) {
	s.compute = compute
}
