//  Copyright 2026 Google LLC
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//     https://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

package run

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// scanPipeLines writes input to scanPipe through an io.Pipe, in writes of at
// most writeSize bytes, and returns the lines scanPipe sends.
func scanPipeLines(input string, writeSize int) []string {
	pr, pw := io.Pipe()
	lines := make(chan string)
	go scanPipe(pr, lines)
	go func() {
		for b := []byte(input); len(b) > 0; {
			n := min(writeSize, len(b))
			if _, err := pw.Write(b[:n]); err != nil {
				break
			}
			b = b[n:]
		}
		pw.Close()
	}()

	var got []string
	for line := range lines {
		got = append(got, line)
	}
	return got
}

func TestScanPipe(t *testing.T) {
	const chunk = bufio.MaxScanTokenSize
	x := func(n int) string { return strings.Repeat("x", n) }

	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "lines",
			input: "one\ntwo\n",
			want:  []string{"one", "two"},
		},
		{
			name:  "last_line_without_newline",
			input: "one\ntwo",
			want:  []string{"one", "two"},
		},
		{
			name:  "empty_lines_kept",
			input: "\n\none\n",
			want:  []string{"", "", "one"},
		},
		{
			name:  "crlf_and_final_cr_dropped",
			input: "one\r\ntwo\r",
			want:  []string{"one", "two"},
		},
		{
			name:  "both_crs_of_cr_cr_lf_dropped",
			input: "one\r\r\ntwo\n",
			want:  []string{"one", "two"},
		},
		{
			name:  "line_of_max_token_size",
			input: x(chunk) + "\ntail\n",
			want:  []string{x(chunk), "tail"},
		},
		{
			name:  "line_of_max_token_size_at_eof",
			input: x(chunk),
			want:  []string{x(chunk)},
		},
		{
			name:  "longer_line_sent_in_chunks",
			input: x(chunk+100) + "\ntail\n",
			want:  []string{x(chunk), x(100), "tail"},
		},
		{
			name:  "line_of_two_full_chunks",
			input: x(2*chunk) + "\ntail\n",
			want:  []string{x(chunk), x(chunk), "tail"},
		},
		{
			// The "\r" of the "\r\n" is the last byte that fits in a chunk.
			name:  "crlf_split_by_chunk_boundary",
			input: x(chunk-1) + "\r\ntail\n",
			want:  []string{x(chunk - 1), "tail"},
		},
		{
			name:  "empty_line_after_line_of_max_token_size",
			input: x(chunk) + "\n\ntail\n",
			want:  []string{x(chunk), "", "tail"},
		},
		{
			name:  "no_output",
			input: "",
			want:  nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The lines must not depend on how the output is split into writes.
			// 4096-byte writes end right at the 64 KiB chunk boundary. One-byte
			// writes are used only for short inputs, since they make the long
			// ones slow.
			writeSizes := []int{7, 4096, len(tc.input)}
			if len(tc.input) <= 4096 {
				writeSizes = append(writeSizes, 1)
			}
			for _, writeSize := range writeSizes {
				t.Run(fmt.Sprintf("writes_of_%d_bytes", writeSize), func(t *testing.T) {
					got := scanPipeLines(tc.input, writeSize)
					if diff := cmp.Diff(tc.want, got); diff != "" {
						t.Errorf("scanPipe(%s input in writes of %d bytes) diff (-want +got):\n%s", tc.name, writeSize, diff)
					}
				})
			}
		})
	}
}
