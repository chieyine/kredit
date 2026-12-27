/** This machine under any of its names. `URL` has already reduced forms such as 127.1 and [0:0::1]. */
export function isLocalHost(hostname: string): boolean {
	const host = hostname
		.toLowerCase()
		.replace(/^\[|\]$/g, '')
		.replace(/\.$/, '');
	return (
		host === 'localhost' ||
		host.endsWith('.localhost') ||
		host === '::' ||
		host === '::1' ||
		host === '0.0.0.0' ||
		/^127\./.test(host) ||
		/^::ffff:(?:7f[0-9a-f]{2}:|0:0$)/.test(host)
	);
}
