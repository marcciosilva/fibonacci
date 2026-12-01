// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package fibonacci

import (
	"bufio"
	"io"
)

// encodeBufferSize is the size of the write buffer used by WriteJSON.
//
// It is big enough to amortize syscalls on large responses while keeping the
// per-request memory overhead small and constant.
const encodeBufferSize = 32 << 10

// WriteJSON writes terms to w as a JSON array of numbers, e.g. [0,1,1,2,3].
//
// Each term must be a base-10 non-negative integer, as produced by Extend; terms
// are written verbatim. Values are JSON numbers (not strings) to match the API
// contract. JSON itself puts no limit on number size; clients that parse numbers
// into IEEE 754 doubles (e.g. JavaScript's JSON.parse) lose precision above 2^53,
// which is documented in the README.
//
// The array is streamed: memory usage does not depend on the size of the output,
// which matters because the total number of digits grows quadratically with n.
// encoding/json would first marshal the whole document into memory.
func WriteJSON(w io.Writer, terms []string) error {
	bw := bufio.NewWriterSize(w, encodeBufferSize)

	if err := bw.WriteByte('['); err != nil {
		return err
	}

	for i, term := range terms {
		if i > 0 {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}

		if _, err := bw.WriteString(term); err != nil {
			return err
		}
	}

	if err := bw.WriteByte(']'); err != nil {
		return err
	}

	return bw.Flush()
}
