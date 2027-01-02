<!-- SPDX-License-Identifier: MPL-2.0 -->
<script lang="ts">
	import {
		DropdownMenu,
		DropdownMenuContent,
		DropdownMenuItem,
		DropdownMenuTrigger
	} from '$lib/components/ui/dropdown-menu';
	import { ServerStatus, type Server } from '../../src/lib/proto/carbonpanel/v1/common_pb';
	import ServerArchiveExport from '../../src/lib/features/servers/ServerArchiveExport.svelte';

	let server = $state<Server>({
		id: 'server-a',
		name: 'Alpha',
		status: ServerStatus.STOPPED
	} as Server);
	let archiveExport = $state<{ show: () => void } | null>(null);
	let menuTrigger = $state<HTMLButtonElement | null>(null);
</script>

<DropdownMenu>
	<DropdownMenuTrigger>
		{#snippet child({ props })}
			<button type="button" {...props} bind:this={menuTrigger} data-testid="server-actions-menu">
				More server actions
			</button>
		{/snippet}
	</DropdownMenuTrigger>
	<DropdownMenuContent>
		<DropdownMenuItem data-testid="server-export-archive" onclick={() => archiveExport?.show()}>
			Export archive
		</DropdownMenuItem>
	</DropdownMenuContent>
</DropdownMenu>

<ServerArchiveExport
	bind:this={archiveExport}
	{server}
	showTrigger={false}
	restoreFocusTo={menuTrigger}
/>
