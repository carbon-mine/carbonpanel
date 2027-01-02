<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import type { Timestamp } from '@bufbuild/protobuf/wkt';
	import { CarbonTag } from '$lib/components/carbon';
	import type { PlayerPresence } from '$lib/proto/carbonpanel/v1/player_pb';
	import { presenceDisplay } from './presentation';

	interface Props {
		presence: PlayerPresence;
		/** The same observation the adjacent presence prose receives. */
		lastSeen?: Timestamp | null;
		size?: 'sm' | 'md';
	}

	let { presence, lastSeen = null, size = 'sm' }: Props = $props();

	const view = $derived(presenceDisplay(presence, lastSeen));
</script>

<CarbonTag type={view.tagType} {size}>{view.label}</CarbonTag>
