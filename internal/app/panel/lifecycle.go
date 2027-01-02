// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import "context"

// lifecycle belongs to the assembly goroutine. Register each resource as
// soon as it is acquired so early returns and normal shutdown unwind alike.
type lifecycle struct {
	cleanup []func()
}

func (l *lifecycle) deferClose(stop func()) {
	l.cleanup = append(l.cleanup, stop)
}

func (l *lifecycle) close() {
	for len(l.cleanup) > 0 {
		last := len(l.cleanup) - 1
		stop := l.cleanup[last]
		l.cleanup = l.cleanup[:last]
		stop()
	}
}

// worker joins before earlier resources (notably storage) are released.
func (l *lifecycle) worker(parent context.Context, run func(context.Context)) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	l.deferClose(func() {
		cancel()
		<-done
	})
}
