<!--
SPDX-License-Identifier: MIT AND MPL-2.0
This file includes DiscoPanel material under the MIT License,
Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
and still applies to that inherited material.
Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
If a copy of the MPL was not distributed with this file, You can obtain
one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import { CarbonButton, CarbonTag, CarbonTextInput, CarbonTile } from '$lib/components/carbon';
	import { Plus, AlertCircle, Code, ChevronDown, ChevronRight, X } from '@lucide/svelte';
	import type { DockerOverrides, VolumeMount } from '$lib/proto/carbonpanel/v1/common_pb';
	import { DockerOverridesSchema, VolumeMountSchema } from '$lib/proto/carbonpanel/v1/common_pb';
	import { clone, create } from '@bufbuild/protobuf';
	import {
		DockerOverridesValidationError,
		normalizeDockerOverrides,
		formatDockerOverrides
	} from '$lib/components/docker-overrides';
	import { toast } from 'svelte-sonner';

	interface Props {
		overrides?: DockerOverrides;
		disabled?: boolean;
		onchange?: (overrides: DockerOverrides | undefined) => void;
		/**
		 * When false the editor renders open under its own heading instead of
		 * behind a second disclosure toggle. Use it wherever the caller
		 * already gates visibility (e.g. inside an accordion item).
		 */
		collapsible?: boolean;
	}

	let { overrides = $bindable(), disabled = false, onchange, collapsible = true }: Props = $props();

	let showAdvanced = $state(false);
	let expanded = $derived(!collapsible || showAdvanced);
	let jsonMode = $state(false);
	let jsonText = $state('');
	let jsonError = $state('');
	let envVarCounter = $state(0); // Counter for unique env var keys
	let labelCounter = $state(0); // Counter for unique label keys

	// Count active overrides for badge
	let activeCount = $derived(() => {
		if (!overrides) return 0;
		let count = 0;
		if (overrides.environment && Object.keys(overrides.environment).length > 0) count++;
		if (overrides.volumes && overrides.volumes.length > 0) count++;
		if (overrides.cpuLimit) count++;
		if (overrides.cpusetCpus) count++;
		if (overrides.memoryLimit) count++;
		if (overrides.networkMode) count++;
		if (overrides.privileged) count++;
		if (overrides.user) count++;
		if (overrides.capAdd && overrides.capAdd.length > 0) count++;
		if (overrides.capDrop && overrides.capDrop.length > 0) count++;
		if (overrides.devices && overrides.devices.length > 0) count++;
		if (overrides.dns && overrides.dns.length > 0) count++;
		if (overrides.labels && Object.keys(overrides.labels).length > 0) count++;
		return count;
	});

	// Initialize JSON text when switching modes
	$effect(() => {
		if (jsonMode) {
			jsonText = formatDockerOverrides(overrides);
		}
	});

	function toggleJsonMode() {
		if (jsonMode) {
			// Parse JSON and update overrides
			try {
				const parsed = jsonText.trim() ? JSON.parse(jsonText) : {};
				// The editor owns the plain-object boundary: the form must hold
				// a real message so save/clone and the dirty fingerprint agree.
				overrides = normalizeDockerOverrides(parsed);
				jsonError = '';
				jsonMode = false;
				onchange?.(overrides);
			} catch (e) {
				jsonError =
					e instanceof DockerOverridesValidationError
						? e.message
						: `Invalid JSON: ${e instanceof Error ? e.message : 'Unknown error'}`;
			}
		} else {
			jsonMode = true;
		}
	}

	function updateJsonText(value: string) {
		jsonText = value;
		try {
			if (value.trim()) {
				JSON.parse(value);
			}
			jsonError = '';
		} catch (e) {
			jsonError = `Invalid JSON: ${e instanceof Error ? e.message : 'Unknown error'}`;
		}
	}

	function updateOverride<K extends keyof Omit<DockerOverrides, '$typeName' | '$unknown'>>(
		key: K,
		value: DockerOverrides[K] | undefined
	) {
		// Keep overrides supplied through JSON or the API when a visual field changes.
		const updates = overrides
			? clone(DockerOverridesSchema, overrides)
			: create(DockerOverridesSchema);

		// Update the specific field
		if (
			value === undefined ||
			value === null ||
			(typeof value === 'string' && !value) ||
			(Array.isArray(value) && value.length === 0) ||
			(typeof value === 'object' && !Array.isArray(value) && Object.keys(value).length === 0) ||
			(typeof value === 'number' && value === 0) ||
			(typeof value === 'bigint' && value === 0n)
		) {
			// A protobuf scalar must retain its default so the transport can omit it.
			updates[key] = create(DockerOverridesSchema)[key];
		} else {
			updates[key] = value;
		}

		// Check if any values remain
		const hasValues = Object.values(updates).some(
			(v) =>
				v !== undefined &&
				v !== null &&
				v !== '' &&
				v !== 0 &&
				v !== 0n &&
				(!Array.isArray(v) || v.length > 0) &&
				(typeof v !== 'object' || Array.isArray(v) || Object.keys(v).length > 0)
		);

		if (hasValues) {
			overrides = create(DockerOverridesSchema, updates);
		} else {
			overrides = undefined;
		}

		onchange?.(overrides);
	}

	// Environment Variables (stored as map object)
	function addEnvVar() {
		const envMap = { ...(overrides?.environment || {}) };
		// Generate unique key name
		let newKey = `VAR_${envVarCounter}`;
		while (newKey in envMap) {
			envVarCounter++;
			newKey = `VAR_${envVarCounter}`;
		}
		envVarCounter++;
		envMap[newKey] = '';
		updateOverride('environment', envMap);
	}

	function updateEnvVar(oldKey: string, newKey: string, value: string) {
		const envMap = { ...(overrides?.environment || {}) };

		// If key changed, remove old key
		if (oldKey !== newKey) {
			delete envMap[oldKey];
		}

		// Add new key/value if key is present
		if (newKey) {
			envMap[newKey] = value;
		}

		const hasKeys = Object.keys(envMap).length > 0;
		updateOverride('environment', hasKeys ? envMap : undefined);
	}

	function removeEnvVar(key: string) {
		const envMap = { ...(overrides?.environment || {}) };
		delete envMap[key];
		const hasKeys = Object.keys(envMap).length > 0;
		updateOverride('environment', hasKeys ? envMap : undefined);
	}

	// Volumes (stored as VolumeMount objects)
	function addVolume() {
		const volumes = [...(overrides?.volumes || [])];
		const newVolume = create(VolumeMountSchema, {
			source: '',
			target: '',
			readOnly: false,
			type: 'bind'
		});
		volumes.push(newVolume);
		updateOverride('volumes', volumes);
	}

	function updateVolume(index: number, volume: VolumeMount | null) {
		const volumes = [...(overrides?.volumes || [])];
		if (volume) {
			volumes[index] = volume;
		} else {
			volumes.splice(index, 1);
		}
		updateOverride('volumes', volumes.length > 0 ? volumes : undefined);
	}

	function updateVolumeField(index: number, field: keyof VolumeMount, value: unknown) {
		const volumes = [...(overrides?.volumes || [])];
		if (volumes[index]) {
			volumes[index] = create(VolumeMountSchema, {
				...volumes[index],
				[field]: value
			});
			updateOverride('volumes', volumes);
		}
	}

	// Labels (stored as map object)
	function addLabel() {
		const labelMap = { ...(overrides?.labels || {}) };
		// Generate unique key name
		let newKey = `LABEL_${labelCounter}`;
		while (newKey in labelMap) {
			labelCounter++;
			newKey = `LABEL_${labelCounter}`;
		}
		labelCounter++;
		labelMap[newKey] = '';
		updateOverride('labels', labelMap);
	}

	function updateLabel(oldKey: string, newKey: string, value: string) {
		const labelMap = { ...(overrides?.labels || {}) };

		// If label key is DiscoKey show warning
		if (newKey.startsWith('carbon-panel.') && oldKey !== newKey) {
			toast.error('This namespace is reserved for system use.');
		}

		// If key changed, remove old key
		if (oldKey !== newKey) {
			delete labelMap[oldKey];
		}

		// Add new key/value if key is present
		if (newKey) {
			labelMap[newKey] = value;
		}

		const hasKeys = Object.keys(labelMap).length > 0;
		updateOverride('labels', hasKeys ? labelMap : undefined);
	}

	function removeLabel(key: string) {
		const labelMap = { ...(overrides?.labels || {}) };
		delete labelMap[key];
		const hasKeys = Object.keys(labelMap).length > 0;
		updateOverride('labels', hasKeys ? labelMap : undefined);
	}
</script>

<div class="space-y-4">
	<div class="flex min-w-0 flex-wrap items-center justify-between gap-2">
		{#if collapsible}
			<button
				type="button"
				onclick={() => (showAdvanced = !showAdvanced)}
				{disabled}
				class="flex items-center gap-2 text-sm font-medium transition-colors hover:text-primary"
			>
				{#if expanded}
					<ChevronDown class="h-4 w-4" />
				{:else}
					<ChevronRight class="h-4 w-4" />
				{/if}
				<span>Docker Container Overrides</span>
				{#if activeCount() > 0}
					<CarbonTag type="gray" size="sm" class="ml-1">{activeCount()}</CarbonTag>
				{/if}
				<span class="ml-1 text-xs text-muted-foreground">(Advanced)</span>
			</button>
		{:else}
			<div class="flex items-center gap-2 text-sm font-medium">
				<span>Docker Container Overrides</span>
				{#if activeCount() > 0}
					<CarbonTag type="gray" size="sm" class="ml-1">{activeCount()}</CarbonTag>
				{/if}
				<span class="ml-1 text-xs text-muted-foreground">(Advanced)</span>
			</div>
		{/if}

		{#if expanded}
			<CarbonButton
				type="button"
				kind="ghost"
				size="sm"
				onclick={toggleJsonMode}
				{disabled}
				class="h-8"
			>
				<Code class="h-3 w-3" />
				{jsonMode ? 'Visual Editor' : 'JSON Editor'}
			</CarbonButton>
		{/if}
	</div>

	{#if expanded}
		<CarbonTile class="overflow-hidden !p-0 select-text">
			{#if jsonMode}
				<div class="px-3 pt-4 sm:px-6 sm:pt-6">
					<div class="space-y-3">
						<textarea
							bind:value={jsonText}
							oninput={(e) => updateJsonText(e.currentTarget.value)}
							{disabled}
							placeholder={'{}'}
							aria-invalid={jsonError ? 'true' : undefined}
							aria-describedby={jsonError ? 'docker-overrides-json-error' : undefined}
							class="focus-ring min-h-50 w-full resize-none rounded-none border border-border bg-background px-4 py-2 font-mono text-xs text-foreground placeholder:text-muted-foreground aria-invalid:border-destructive {jsonError
								? 'border-destructive'
								: ''}"></textarea>
						{#if jsonError}
							<div
								id="docker-overrides-json-error"
								role="alert"
								class="flex items-center gap-2 text-xs text-destructive"
							>
								<AlertCircle class="h-3 w-3" />
								{jsonError}
							</div>
						{/if}
						<div class="flex justify-end">
							<CarbonButton
								type="button"
								kind="primary"
								size="sm"
								onclick={toggleJsonMode}
								disabled={disabled || !!jsonError}
							>
								Apply JSON
							</CarbonButton>
						</div>
					</div>
				</div>
			{:else}
				<div class="space-y-6 px-3 pt-4 sm:px-6 sm:pt-6">
					<!-- Environment Variables -->
					<div class="space-y-3">
						<div class="flex items-center justify-between">
							<h3 class="text-sm font-medium text-foreground">Environment Variables</h3>
							<CarbonButton
								type="button"
								kind="ghost"
								size="sm"
								onclick={addEnvVar}
								{disabled}
								class="h-7 text-xs"
							>
								<Plus class="h-3 w-3" />
								Add Variable
							</CarbonButton>
						</div>
						{#if overrides?.environment && Object.keys(overrides.environment).length > 0}
							<div class="rounded-none border border-border bg-muted/20 p-3">
								<div class="space-y-2">
									{#each Object.entries(overrides.environment) as [key, value], index (key)}
										<div class="flex items-center gap-2">
											<CarbonTextInput
												value={key}
												onchange={(e) => updateEnvVar(key, e.currentTarget.value, value)}
												placeholder="VARIABLE_NAME"
												aria-label={`Environment variable ${index + 1} name`}
												{disabled}
												class="min-w-0 flex-1 [&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
											/>
											<span class="text-xs text-muted-foreground">=</span>
											<CarbonTextInput
												{value}
												oninput={(e) => updateEnvVar(key, key, e.currentTarget.value)}
												placeholder="value"
												aria-label={`Environment variable ${index + 1} value`}
												{disabled}
												class="min-w-0 flex-1 [&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
											/>
											<CarbonButton
												type="button"
												kind="ghost"
												size="sm"
												iconOnly
												aria-label={`Remove environment variable ${key}`}
												onclick={() => removeEnvVar(key)}
												{disabled}
												class="h-8 w-8 hover:bg-destructive/10 hover:text-destructive"
											>
												<X class="h-3 w-3" />
											</CarbonButton>
										</div>
									{/each}
								</div>
							</div>
						{:else}
							<div class="text-xs text-muted-foreground italic">
								No environment variables configured
							</div>
						{/if}
					</div>

					<!-- Volume Mounts -->
					<div class="space-y-3">
						<div class="flex items-center justify-between">
							<h3 class="text-sm font-medium text-foreground">Volume Mounts</h3>
							<CarbonButton
								type="button"
								kind="ghost"
								size="sm"
								onclick={addVolume}
								{disabled}
								class="h-7 text-xs"
							>
								<Plus class="h-3 w-3" />
								Add Volume
							</CarbonButton>
						</div>
						{#if overrides?.volumes && overrides.volumes.length > 0}
							<div class="rounded-none border border-border bg-muted/20 p-3">
								<div class="space-y-3">
									{#each overrides.volumes as volume, i (i)}
										<div class="space-y-2 rounded-none border border-border bg-background/50 p-2">
											<div class="flex items-center gap-2">
												<div class="grid min-w-0 flex-1 grid-cols-1 gap-2 md:grid-cols-2">
													<CarbonTextInput
														value={volume.source}
														onchange={(e) => updateVolumeField(i, 'source', e.currentTarget.value)}
														placeholder="/host/path or volume-name"
														aria-label={`Volume mount ${i + 1} source`}
														{disabled}
														class="min-w-0 [&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
													/>
													<CarbonTextInput
														value={volume.target}
														onchange={(e) => updateVolumeField(i, 'target', e.currentTarget.value)}
														placeholder="/container/path"
														aria-label={`Volume mount ${i + 1} target`}
														{disabled}
														class="min-w-0 [&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
													/>
												</div>
												<CarbonButton
													type="button"
													kind="ghost"
													size="sm"
													iconOnly
													aria-label={`Remove volume mount ${i + 1}`}
													onclick={() => updateVolume(i, null)}
													{disabled}
													class="h-8 w-8 hover:bg-destructive/10 hover:text-destructive"
												>
													<X class="h-3 w-3" />
												</CarbonButton>
											</div>
											<div class="flex items-center gap-4 pl-1">
												<label class="flex items-center gap-2">
													<input
														type="checkbox"
														class="focus-ring h-3 w-3 shrink-0 cursor-pointer accent-primary"
														checked={volume.readOnly}
														onchange={(e) => {
															updateVolumeField(i, 'readOnly', e.currentTarget.checked);
															if (e.currentTarget.checked) updateVolumeField(i, 'createDir', false);
														}}
														{disabled}
													/>
													<span class="text-xs text-muted-foreground">Read Only</span>
												</label>
												<label class="flex items-center gap-2">
													<input
														type="checkbox"
														class="focus-ring h-3 w-3 shrink-0 cursor-pointer accent-primary"
														checked={volume.createDir}
														onchange={(e) => {
															updateVolumeField(i, 'createDir', e.currentTarget.checked);
															if (e.currentTarget.checked) {
																updateVolumeField(i, 'readOnly', false);
															}
														}}
														{disabled}
													/>
													<span class="text-xs text-muted-foreground">Pre-create Dir</span>
												</label>
												<select
													value={volume.type || 'bind'}
													onchange={(e) => updateVolumeField(i, 'type', e.currentTarget.value)}
													{disabled}
													aria-label={`Mount type for volume mount ${i + 1}`}
													class="focus-ring h-6 rounded-none border border-border bg-background px-1 text-xs"
												>
													<option value="bind">Bind Mount</option>
													<option value="volume">Volume</option>
												</select>
											</div>
										</div>
									{/each}
								</div>
							</div>
						{:else}
							<div class="text-xs text-muted-foreground italic">No volume mounts configured</div>
						{/if}
					</div>

					<!-- Resource Limits -->
					<div class="grid grid-cols-1 gap-4 md:grid-cols-3">
						<CarbonTextInput
							id="cpu-limit"
							label="CPU Limit (cores)"
							type="number"
							step="0.5"
							min="0"
							placeholder="e.g., 2.5"
							value={overrides?.cpuLimit ? String(overrides.cpuLimit) : ''}
							onchange={(e) =>
								updateOverride(
									'cpuLimit',
									e.currentTarget.value ? Number(e.currentTarget.value) : undefined
								)}
							{disabled}
							class="[&_input]:h-8 [&_input]:text-xs"
						/>
						<CarbonTextInput
							id="cpuset-cpus"
							label="CPU Pinning (Cpuset)"
							type="text"
							placeholder="e.g., 0,1 or 0-3"
							value={overrides?.cpusetCpus || ''}
							onchange={(e) =>
								updateOverride(
									'cpusetCpus',
									e.currentTarget.value ? e.currentTarget.value.trim() : undefined
								)}
							{disabled}
							class="[&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
						/>
						<div class="space-y-2">
							<CarbonTextInput
								id="memory-limit"
								label="Memory request (MB)"
								aria-describedby="memory-limit-advisory"
								type="number"
								min="512"
								placeholder="e.g., 8192"
								value={overrides?.memoryLimit ? overrides.memoryLimit.toString() : ''}
								onchange={(e) => {
									const raw = e.currentTarget.value.trim();
									if (raw === '') {
										updateOverride('memoryLimit', undefined);
										return;
									}
									if (!/^\d+$/.test(raw)) return;
									updateOverride('memoryLimit', BigInt(raw));
								}}
								{disabled}
								class="[&_input]:h-8 [&_input]:text-xs"
							/>
							<p id="memory-limit-advisory" class="min-w-0 text-xs text-muted-foreground">
								The requested cap is advisory until the engine confirms enforcement. The engine
								ignores it when reporting
								<code class="[overflow-wrap:anywhere]">memory_limit_unsupported</code>.
							</p>
						</div>
					</div>

					<!-- Network & Restart -->
					<div class="grid grid-cols-1 gap-4 md:grid-cols-2">
						<CarbonTextInput
							id="network-mode"
							label="Network Mode"
							type="text"
							placeholder="bridge (default)"
							value={overrides?.networkMode || ''}
							onchange={(e) => updateOverride('networkMode', e.currentTarget.value || undefined)}
							{disabled}
							class="[&_input]:h-8 [&_input]:text-xs"
						/>
						<CarbonTextInput
							id="restart-policy"
							label="Restart Policy"
							type="text"
							placeholder="unless-stopped"
							value={overrides?.restartPolicy || ''}
							onchange={(e) => updateOverride('restartPolicy', e.currentTarget.value || undefined)}
							{disabled}
							class="[&_input]:h-8 [&_input]:text-xs"
						/>
					</div>

					<!-- DNS Servers -->
					<div class="space-y-2">
						<CarbonTextInput
							id="dns-servers"
							label="DNS Servers"
							type="text"
							placeholder="e.g., 8.8.8.8, 1.1.1.1"
							value={overrides?.dns?.join(', ') || ''}
							onchange={(e) => {
								const value = e.currentTarget.value;
								if (!value) {
									updateOverride('dns', undefined);
								} else {
									const servers = value
										.split(',')
										.map((s) => s.trim())
										.filter((s) => s);
									updateOverride('dns', servers.length > 0 ? servers : undefined);
								}
							}}
							{disabled}
							class="[&_input]:h-8 [&_input]:text-xs"
						/>
						<p class="text-xs text-muted-foreground">Comma-separated DNS server addresses</p>
					</div>

					<!-- Security Options -->
					<div class="space-y-3">
						<h3 class="text-sm font-medium text-foreground">Security Options</h3>
						<div class="flex flex-wrap gap-4 pl-4">
							<label for="privileged-mode" class="flex cursor-pointer items-center gap-2">
								<input
									id="privileged-mode"
									type="checkbox"
									class="focus-ring h-4 w-4 shrink-0 cursor-pointer accent-primary"
									checked={overrides?.privileged || false}
									onchange={(event) => updateOverride('privileged', event.currentTarget.checked)}
									{disabled}
								/>
								<span class="text-sm">Privileged Mode</span>
							</label>
						</div>
					</div>

					<!-- User -->
					<div class="space-y-2">
						<CarbonTextInput
							id="user"
							label="Run As User"
							type="text"
							placeholder="1000:1000 or username"
							value={overrides?.user || ''}
							onchange={(e) => updateOverride('user', e.currentTarget.value || undefined)}
							{disabled}
							class="[&_input]:h-8 [&_input]:text-xs"
						/>
					</div>

					<!-- Entrypoint -->
					<div class="space-y-2">
						<CarbonTextInput
							id="entrypoint"
							label="Entrypoint"
							type="text"
							placeholder="/bin/sh, -c, echo &quot;hello&quot;"
							value={overrides?.entrypoint?.join(', ') || ''}
							onchange={(e) => {
								const value = e.currentTarget.value;
								if (!value) {
									updateOverride('entrypoint', undefined);
								} else {
									const parts = value
										.split(',')
										.map((s) => s.trim())
										.filter((s) => s);
									updateOverride('entrypoint', parts.length > 0 ? parts : undefined);
								}
							}}
							{disabled}
							class="[&_input]:h-8 [&_input]:text-xs"
						/>
						<p class="text-xs text-muted-foreground">Comma-separated arguments</p>
					</div>

					<!-- Labels -->
					<div class="space-y-3">
						<div class="flex items-center justify-between">
							<h3 class="text-sm font-medium text-foreground">Labels</h3>
							<CarbonButton
								type="button"
								kind="ghost"
								size="sm"
								onclick={addLabel}
								{disabled}
								class="h-7 text-xs"
							>
								<Plus class="h-3 w-3" />
								Add Label
							</CarbonButton>
						</div>
						{#if overrides?.labels && Object.keys(overrides.labels).length > 0}
							<div class="rounded-none border border-border bg-muted/20 p-3">
								<div class="space-y-2">
									{#each Object.entries(overrides.labels) as [key, value], index (key)}
										<div class="flex items-center gap-2">
											<CarbonTextInput
												value={key}
												onchange={(e) => updateLabel(key, e.currentTarget.value, value)}
												placeholder="LABEL_NAME"
												aria-label={`Label ${index + 1} name`}
												{disabled}
												class="min-w-0 flex-1 [&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
											/>
											<span class="text-xs text-muted-foreground">=</span>
											<CarbonTextInput
												{value}
												oninput={(e) => updateLabel(key, key, e.currentTarget.value)}
												placeholder="value"
												aria-label={`Label ${index + 1} value`}
												{disabled}
												class="min-w-0 flex-1 [&_input]:h-8 [&_input]:font-mono [&_input]:text-xs"
											/>
											<CarbonButton
												type="button"
												kind="ghost"
												size="sm"
												iconOnly
												aria-label={`Remove label ${key}`}
												onclick={() => removeLabel(key)}
												{disabled}
												class="h-8 w-8 hover:bg-destructive/10 hover:text-destructive"
											>
												<X class="h-3 w-3" />
											</CarbonButton>
										</div>
									{/each}
								</div>
							</div>
						{:else}
							<div class="text-xs text-muted-foreground italic">No labels configured</div>
						{/if}
					</div>
				</div>
			{/if}
		</CarbonTile>
	{/if}
</div>
