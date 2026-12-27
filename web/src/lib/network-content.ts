export const network = [
	{
		key: 'manufacturers',
		label: 'Manufacturers',
		short: 'Supply distributors on credit without losing track of what is outside.',
		title: 'Stop carrying millions in unpaid distributor invoices on paper and Excel.',
		description:
			'Put every distributor credit sale in writing, lock in a bank mandate before loading the truck, and see overdue balances the same day they fall due.',
		action: 'Set up your business',
		href: '/signin?next=%2Fworkspace%2Ftoday',
		panel: [
			['Distributors', 'Each distributor with their own credit limit and days to pay'],
			['What is due', 'Money expected this week and anything already overdue'],
			['Bank mandates', 'Confirm the buyer’s bank link is active before dispatch']
		],
		steps: [
			['Bring your distributors on', 'Upload the customer list you already have, or test with one distributor first.'],
			[
				'Lock the terms before dispatch',
				'Set a credit limit, write down the goods and payment dates, and let the distributor accept before stock leaves the warehouse.'
			],
			[
				'Track waybills and payments together',
				'Log dispatch, confirm what arrived, and follow every transfer or direct debit until the balance is zero.'
			]
		],
		next: 'Your distributors can use the same account to give credit to their own shops, and you never see their buyers.'
	},
	{
		key: 'distributors',
		label: 'Distributors',
		short: 'Buy from factories and supply market shops without mixing the two books.',
		title: 'Keep what you owe the factory separate from what shops owe you.',
		description:
			'See what you took on credit from suppliers and what retailers owe you in one place, without losing track inside WhatsApp chats and exercise books.',
		action: 'Open your account',
		href: '/signin?next=%2Fstart',
		panel: [
			['What you owe', 'Every factory invoice and when it is due'],
			['Owed to you', 'Every shop in the market and their exact balance'],
			['Deliveries', 'Waybills and any short cartons reported']
		],
		steps: [
			['Accept your supplier link', 'Open the link your factory sent and confirm your business details once.'],
			['Check every delivery', 'Confirm what arrived at your store and report damaged or short cartons immediately.'],
			[
				'Give credit to your own shops',
				'Invite your retailers, agree on due dates before loading, and stop chasing balances on the phone.'
			]
		],
		next: 'When a shop pays you, that money stays yours. Your supplier never sees your customer list or your margin.'
	},
	{
		key: 'retailers',
		label: 'Retailers',
		short: 'Track stock you took on credit and regular customers who pay in parts.',
		title: 'Stop losing track of who promised to pay on Friday.',
		description:
			'Keep an eye on what you owe your wholesaler alongside what trusted customers in your area still owe the shop.',
		action: 'Open your account',
		href: '/signin?next=%2Fstart',
		panel: [
			['Stock taken on credit', 'What you collected and the exact day to pay'],
			['Customer balances', 'Who still owes the shop and how much is left'],
			['Receipts', 'Clear payment proof for both you and your buyer']
		],
		steps: [
			[
				'Connect with your wholesaler',
				'Accept their link, review the goods and due dates, and confirm when stock lands.'
			],
			[
				'Sell to regular customers',
				'Send a private WhatsApp link to repeat buyers so they see the full price and payment dates clearly.'
			],
			['Confirm transfers as they land', 'Mark cash or bank transfers received and keep your shop credit book clean.']
		],
		next: 'Walk-in customers do not need CAC papers or an app — everything opens in their phone browser.'
	},
	{
		key: 'consumers',
		label: 'Consumers',
		short: 'Buy for yourself and pay in clear, agreed instalments.',
		title: 'See the exact price and dates before you say yes.',
		description: 'Check the seller, total amount, and every payment date on your phone before confirming anything.',
		action: 'View my purchases',
		href: '/signin?next=%2Fpersonal%2Fpurchases',
		panel: [
			['Total price', 'Shown clearly in naira before you accept'],
			['Due dates', 'Every instalment date in front of you'],
			['Paid so far', 'Updated as soon as the shop confirms your transfer']
		],
		steps: [
			['Open the link from your seller', 'Sign in with your email or WhatsApp number — no app needed.'],
			['Check the terms', 'Read the goods, total amount, and payment dates carefully before accepting.'],
			['Keep your receipts', 'Track every payment you make and report right away if an item arrived damaged.']
		],
		next: 'Your personal purchases stay private and separate from any business account.'
	}
] as const;
export type NetworkRole = (typeof network)[number]['key'];

export const tradeSteps = [
	['Before goods leave', 'Add your buyer, agree on the price and payment dates, and let them link their bank.'],
	[
		'When goods move',
		'Mark dispatch and upload the waybill. If any carton is missing or spoilt, only that part is held.'
	],
	['When payment enters', 'Confirm bank transfers once you see your alert, so both sides know what is left.'],
	[
		'If payment is late',
		'Reminders go out first. After the grace days pass, Kredit debits their bank if they set up a mandate.'
	]
] as const;
