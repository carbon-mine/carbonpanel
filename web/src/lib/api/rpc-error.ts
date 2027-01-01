import { Code, ConnectError } from '@connectrpc/connect';

// The server prefixes a total provider outage with this marker after reducing
// the failure to provider names and classified error kinds. Those messages are
// already UI-safe and should not be replaced by the generic connection copy.
const PROVIDER_UNAVAILABLE_PREFIX = 'provider search unavailable:';

function isProviderUnavailable(error: ConnectError): boolean {
	return (error.rawMessage ?? '').startsWith(PROVIDER_UNAVAILABLE_PREFIX);
}

/**
 * Render an RPC failure inline without leaking a transport code prefix such as
 * `[failed_precondition]`. Toast copy may keep the transport formatting; the
 * active surface stays readable.
 */
export function inlineRpcMessage(error: unknown, fallback: string): string {
	const message = error instanceof Error && error.message ? error.message : fallback;
	const stripped = message.replace(/^\s*(?:\[[a-z0-9_]+\]\s*)+/i, '').trim();
	return stripped || fallback;
}

/** Convert transport failures into useful UI copy without leaking protocol details. */
export function formatRpcError(error: unknown, fallback: string): string {
	if (!(error instanceof ConnectError)) return fallback;

	switch (error.code) {
		case Code.Unavailable:
			if (isProviderUnavailable(error)) return error.rawMessage;
			return 'Carbon Panel could not reach the server. Check the API connection and try again.';
		case Code.Internal:
			if (isProviderUnavailable(error)) return error.rawMessage;
			return fallback;
		case Code.Unimplemented:
			return 'This operation is not supported by the connected server.';
		case Code.DeadlineExceeded:
			return 'The request timed out. Try again.';
		case Code.InvalidArgument:
		case Code.PermissionDenied:
		case Code.NotFound:
		case Code.AlreadyExists:
		case Code.FailedPrecondition:
		case Code.ResourceExhausted:
			return error.rawMessage || fallback;
		default:
			return fallback;
	}
}
