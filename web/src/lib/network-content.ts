export const network = [
	{
		key: 'manufacturers',
		label: 'Manufacturers',
		short: 'You make the goods and give distributors time to pay.',
		title: 'Know what every distributor owes you before cash gets trapped.',
		description:
			'Put every distributor credit sale in writing, lock in the bank mandate before stock leaves the warehouse, and catch late payments early so your cash stays moving.',
		action: 'Set up your business',
		href: '/signin?next=%2Fworkspace%2Ftoday',
		panel: [
			['Distributors', 'Each one with their own credit limit and terms'],
			['Outstanding', 'What is due this week, and what is already overdue'],
			['Mandates', 'Which bank permissions are active before dispatch']
		],
		steps: [
			[
				'Bring your distributors on',
				'Upload the list you already keep, or invite one distributor first to test it out. Each distributor confirms their business before joining.'
			],
			[
				'Lock in terms before loading',
				'Set a limit for each customer, then record the goods, amount, and payment dates. Your distributor reads and accepts the terms before stock leaves the warehouse.'
			],
			[
				'Track delivery and repayment together',
				'Log dispatch, confirm what arrived, and follow every naira paid back. Overdue balances are flagged the same day they fall due.'
			]
		],
		next: 'Your distributors can also sell on credit to their own shops from the same account. Those sales belong to them, and you never see them.'
	},
	{
		key: 'distributors',
		label: 'Distributors',
		short: 'You buy from factories and supply shops on credit.',
		title: 'Keep what you owe and what shops owe you straight.',
		description:
			'Track stock you took from manufacturers and credit you gave retailers in one workspace, without mixing up the two books or losing cash in WhatsApp chats.',
		action: 'Open your account',
		href: '/signin?next=%2Fstart',
		panel: [
			['You owe', 'Each supplier, with the next due date'],
			['Owed to you', 'Each shop, with the exact balance left'],
			['Deliveries', 'What arrived, and any short cartons reported']
		],
		steps: [
			[
				'Accept your supplier invitation',
				'Open the link your manufacturer sent. Connect your existing business or set it up once in minutes.'
			],
			[
				'Keep track of what you owe',
				'Check the goods and dates on each order, confirm what arrived at your store, and see all supplier due dates in one place.'
			],
			[
				'Sell on credit to your own shops',
				'Finish your selling checks, invite your retailers, and stop chasing balances across paper books and voice notes.'
			]
		],
		next: 'When a shop pays you, that money stays yours. It never automatically pays your supplier unless you send it yourself.'
	},
	{
		key: 'retailers',
		label: 'Retailers',
		short: 'You take stock from wholesalers and sell to everyday buyers.',
		title: 'Keep the shop credit book clean.',
		description:
			'See what you took from your distributor and when it is due, alongside what your regular customers still owe you.',
		action: 'Open your account',
		href: '/signin?next=%2Fstart',
		panel: [
			['Stock on credit', 'What you collected, and the exact day to pay'],
			['Your customers', 'Who still owes the shop, and how much'],
			['Receipts', 'Clear proof of every naira paid on both sides']
		],
		steps: [
			[
				'Connect to your distributor',
				'Accept their invitation with your business account and check the goods, prices, and due dates before agreeing.'
			],
			[
				'Confirm what arrived',
				'Check every delivery, report damaged or short cartons immediately, and see your real remaining balance.'
			],
			[
				'Sell to your own customers',
				'Record credit sales to other shops or send a private link to an individual customer. Each sale keeps its own clear terms.'
			]
		],
		next: 'An everyday customer does not need to register a business. Send them a private link and they can read and confirm on their phone.'
	},
	{
		key: 'consumers',
		label: 'Consumers',
		short: 'You buy for yourself and pay in agreed parts.',
		title: 'See the full price and dates before you agree.',
		description:
			'The seller, total amount, payment dates, and delivery record are all in front of you before you accept anything.',
		action: 'View my purchases',
		href: '/signin?next=%2Fpersonal%2Fpurchases',
		panel: [
			['Total to pay', 'Shown clearly in full before you accept'],
			['Payment dates', 'Every instalment and the exact day it is due'],
			['Paid so far', 'Updated as soon as the seller confirms payment']
		],
		steps: [
			[
				'Open the link sent to you',
				'Use the private purchase link from your seller and sign in with your email or WhatsApp number.'
			],
			[
				'Check everything before accepting',
				'Review the total, any disclosed charges, and the due dates. Giving bank permission is a separate step and your choice.'
			],
			[
				'Follow every payment',
				'See what you have paid and what is left, report an issue if goods arrive damaged, and keep your own receipt.'
			]
		],
		next: 'Your personal purchases stay private and separate from any business account. No business registration is needed.'
	}
] as const;
export type NetworkRole = (typeof network)[number]['key'];

export const tradeSteps = [
	['Connect', 'Invite a customer you already trade with. They open their own account and confirm their business once.'],
	[
		'Agree',
		'Write down the goods, price, and due dates. Your customer accepts and gives bank permission before stock moves.'
	],
	[
		'Deliver',
		'Log what was sent and what arrived. Attach the waybill or photo, and hold only disputed cartons if anything is short.'
	],
	[
		'Get paid',
		'Watch due dates, confirm bank transfers as they land, and collect overdue balances without endless phone calls.'
	]
] as const;
