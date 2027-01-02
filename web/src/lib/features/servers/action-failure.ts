// SPDX-License-Identifier: MPL-2.0
import { toast } from 'svelte-sonner';
import { wasRpcErrorToasted } from '../../api/rpc-client';

/**
 * Report a failed server action unless the RPC interceptor already toasted the
 * same failure. The interceptor tags the error it throws, so a backend refusal
 * (for example "node is not running") stays at exactly one toast while an
 * ordinary error still surfaces its own message.
 */
export function reportServerActionFailure(verb: string, error: unknown): void {
	if (wasRpcErrorToasted(error)) return;
	toast.error(
		`Failed to ${verb} server: ${error instanceof Error ? error.message : 'Unknown error'}`
	);
}
