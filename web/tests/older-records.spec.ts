import { expect, test } from '@playwright/test';

test('older privacy requests load below the first page until none remain', async ({ page, context, baseURL }) => {
	await context.addCookies([{ name: 'kredit_session', value: 'older-records-fixture', url: baseURL! }]);
	await page.route('**/api/v1/**', (route) => route.fulfill({ json: {} }));
	await page.route('**/api/v1/me', (route) =>
		route.fulfill({ json: { user: { id: 'person' }, organizations: [], mfa_enrolled: true } })
	);
	const item = (id: string, reason: string) => ({
		id,
		request_type: 'ACCESS',
		state: 'REJECTED',
		due_at: '2026-08-01T00:00:00Z',
		version: 1,
		decision_reason: reason
	});
	const marks: (string | null)[] = [];
	await page.route('**/api/v1/me/privacy-requests**', (route) => {
		const before = new URL(route.request().url()).searchParams.get('before');
		marks.push(before);
		return route.fulfill({
			json: before
				? { requests: [item('second', 'Older reason')] }
				: { requests: [item('first', 'Newer reason')], next_before: '1.5.mark' }
		});
	});
	await page.goto('/account/privacy');
	await expect(page.getByText('Newer reason')).toBeVisible();
	await expect(page.getByText('Older reason')).toHaveCount(0);
	const older = page.getByRole('button', { name: /Show older/ });
	await older.click();
	await expect(page.getByText('Older reason')).toBeVisible();
	await expect(page.getByText('Newer reason')).toBeVisible();
	await expect(older).toHaveCount(0);
	expect(marks).toEqual([null, '1.5.mark']);
});
