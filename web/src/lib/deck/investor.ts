import type { Slide } from './types';

/*
 * The investor deck, written at launch with no volume behind it yet.
 *
 * Pre-traction, so it argues from three grounded facts: Nigerian traders cannot
 * rely on expensive bank loans, goods credit is the real credit system (visible
 * in published filings), and the product is built rather than described.
 */
export const investorDeck: Slide[] = [
	{
		kind: 'cover',
		record: true,
		eyebrow: 'Pre-seed · Nigeria',
		title: 'Fix repayment on Nigerian<br /><em>goods credit.</em>',
		lede: 'Banks do not fund ordinary Nigerian traders. Wholesalers do, by giving stock on credit. Kredit locks in the agreement, delivery proof, and bank permission before goods leave the warehouse.',
		meta: 'Kredit Technologies Limited · RC 9834452'
	},
	{
		kind: 'steps',
		eyebrow: 'First principles',
		title: 'Banks do not fund traders. Goods credit does.',
		lede: 'Credit in Nigeria does not break when stock is given out. It breaks when it is time to pay.',
		points: [
			[
				'Bank loans are out of reach',
				'Borrowing from Nigerian banks is expensive, interest is too high, and collateral rules lock small traders out.'
			],
			[
				'Goods credit keeps trade alive',
				'Manufacturers and wholesalers give stock on credit every day so shops can sell and pay later.'
			],
			[
				'Trapped cash chokes wholesalers',
				'Paper books and WhatsApp chats break down at repayment. Cash gets stuck in the market and wholesalers cannot restock.'
			]
		]
	},
	{
		kind: 'figures',
		eyebrow: 'The problem, in their own filings',
		title: 'Sales flat. Money trapped in trade up 22%.',
		lede: 'Ten listed Nigerian food and drinks manufacturers, first quarter 2026 against the same quarter of 2025.',
		figures: [
			{ label: 'Combined turnover', value: '₦1.78tn', note: '₦1.76tn a year before.' },
			{ label: 'Owed by the trade', value: '₦515.3bn', note: 'Up from ₦423.4bn.', tone: 'alert' },
			{ label: 'Cash from operations', value: '−71%', note: 'BUA Foods. Nestlé Nigeria halved.', tone: 'alert' }
		],
		source: 'BusinessDay analysis of Q1 2026 filings.'
	},
	{
		kind: 'bars',
		eyebrow: 'Owed by the trade, a year apart',
		title: 'The profit is booked. The cash is with the distributor.',
		bars: [
			{ label: 'NASCON Allied', before: 17.8, after: 60.2 },
			{ label: 'BUA Foods', before: 20.4, after: 85.1 },
			{ label: 'Nestlé Nigeria', before: 5.4, after: 26.9 }
		],
		barLabels: ['Q1 2025', 'Q1 2026'],
		source: 'BusinessDay analysis of Q1 2026 filings. Naira billions.'
	},
	{
		kind: 'quote',
		eyebrow: 'Why it lasts',
		title: 'They cannot stop giving credit, and they cannot collect it.',
		quote: {
			text: 'Credit sales are now a survival tool for the sector. It helps manufacturers keep products in circulation while giving retailers breathing room.',
			who: 'Uchenna Uzo, Faculty Director, Lagos Business School'
		},
		note: 'Tighten credit and volume falls, in a market where 83% of households are already cutting back. Extend it and the receivable grows with nothing behind it.',
		source: 'BusinessDay, Q1 2026; BCG household survey.'
	},
	{
		kind: 'chain',
		eyebrow: 'Who ends up carrying it',
		title: 'The supply chain has no shared record in it.',
		tiers: [
			['Manufacturer', 'Carries the unpaid credit at the top as trade debtors.'],
			['Distributor', 'Takes stock on credit and gives stock on credit down.'],
			['Retailer', 'Shops, kiosks, open markets. Too small for a bank facility.'],
			['Customer', 'Buys household goods on credit from the local shop.']
		],
		figures: [
			{ label: 'Traditional trade', value: '9 in 10', note: 'Naira of Nigerian retail.' },
			{ label: 'Small businesses', value: '39.6m', note: '44% of informal ones are in retail and trade.' },
			{ label: 'Unmet credit gap', value: '$32.2bn', note: 'Roughly ₦13tn.' }
		],
		source: 'FieldAssist; SMEDAN; IFC “Market Bite Nigeria” (2023); Moniepoint informal economy survey.'
	},
	{
		kind: 'compare',
		eyebrow: 'The wedge',
		title: 'Others try to lend cash. We fix the credit already moving.',
		compare: [
			{
				heading: 'Loan apps and bookkeeping tools',
				items: [
					'Ask for statements, collateral, and files small traders do not have.',
					'The lender carries credit risk and needs a balance sheet to grow.',
					'Bookkeeping apps only record debt after goods are already gone.'
				]
			},
			{
				heading: 'Kredit',
				items: [
					'The supplier already knows the buyer and already made the credit decision.',
					'We lock in the agreement, delivery proof, and bank permission before dispatch.',
					'No loan book and no credit risk. We are paid out of the trade itself.'
				]
			}
		]
	},
	{
		kind: 'split',
		eyebrow: 'Where we are',
		title: 'The product is already built. Test it yourself.',
		lede: 'Everything is live and working: written agreements, bank permission across four Nigerian providers, kobo-exact balances, disputes that hold only missing or spoilt cartons, and full audit history.',
		points: [
			[
				'Built for real Nigerian trade',
				'Kobo-exact ledger, private customer lists per seller, shared buyer track record, and early or part payments.'
			],
			[
				'Four Nigerian payment rails',
				'Connected to Mono, Paystack, Flutterwave, and Monnify with automatic recovery if a bank network drops.'
			],
			['What is left', 'Live transaction volume. We are pre-revenue and onboarding our first wholesalers now.']
		],
		note: 'Live at kredit.ng. The demo runs without signing in.'
	},
	{
		kind: 'steps',
		eyebrow: 'The product',
		title: 'Four steps for every credit sale.',
		points: [
			['Connect', 'The supplier invites a buyer, who opens their account and confirms their business once.'],
			['Agree', 'Goods, price, and due dates go on record. The buyer accepts and gives bank permission.'],
			['Deliver', 'Dispatch and receipt are logged against the sale, with waybills or photos attached.'],
			['Settle', 'Payments run on agreed dates. Disputed cartons hold only the contested amount.']
		]
	},
	{
		kind: 'split',
		eyebrow: 'The model',
		title: 'Paid out of the trade, not out of a loan.',
		points: [
			['₦0 monthly fee, ₦0 joining fee', 'Writing a sale down costs nothing before the first live trade.'],
			[
				'0.25% seller fee only on settled sales',
				'Sellers pay ₦0 upfront and ₦0 on defaults—only 0.25% once money actually lands.'
			],
			[
				'1% + bank fee on overdue collections',
				'On-time buyers pay ₦0 extra; if Kredit has to debit an overdue buyer, the buyer pays 1% plus the bank fee.'
			]
		],
		note: 'Rates are published at kredit.ng/pricing. Our 0.25% and 1% stay net margin across Mono, Paystack, and Monnify.'
	},
	{
		kind: 'steps',
		eyebrow: 'Distribution',
		title: 'One wholesaler brings its whole network.',
		lede: 'We do not chase corner shops one by one. Experienced banking DSAs sign the suppliers who already hold the leverage.',
		points: [
			['Deploy field DSAs', 'Agents with Nigerian banking sales experience sign anchor wholesalers and manufacturers.'],
			[
				'Distributors follow the stock',
				'When a supplier requires Kredit before loading the van, buyers accept terms to keep receiving goods.'
			],
			[
				'Buyers become sellers',
				'A distributor paying its supplier on Kredit uses the same account to collect from its shops.'
			]
		]
	},
	{
		kind: 'split',
		eyebrow: 'The team',
		title: 'Known each other 15+ years. Built together before.',
		lede: 'Both of our parents deal in FMCG. We grew up watching wholesale credit books, stalled repayments, and stock disputes up close.',
		points: [
			[
				'Nelson Chieyine · Commercial, Product & Field Ops',
				'Co-founded Privi Test with Eniola (featured by Forbes); led 90+ frontline staff across northern Nigeria; MBBS, MPH, Data Science & AI.'
			],
			[
				'Eniola Ajani · Technical Lead & Engineering',
				'Nearly 10 years building fintech and ML systems (OneMain Financial, Bankly, Modus Create, Omdena, Privi Test); BSc Computer Science.'
			],
			['Why we move fast', 'Zero co-founder risk, real fintech engineering, and direct field discipline in Nigeria.']
		]
	},
	{
		kind: 'split',
		eyebrow: 'Risks, stated plainly',
		title: 'What has to go right.',
		points: [
			[
				'Bank debits must succeed often enough',
				'A debit can fail, and we do not guarantee repayment. Connecting four providers with automatic recovery keeps collections moving when one bank rail is down.'
			],
			[
				'Manufacturers move slowly',
				'A listed company does not sign in a week. Field DSAs start with fast-moving wholesale distributors for one cycle first.'
			],
			[
				'Payment rules can change',
				'Direct debit in Nigeria is actively regulated. We work strictly through licensed providers rather than holding funds ourselves.'
			]
		]
	},
	{
		kind: 'cover',
		eyebrow: 'Next step',
		title: 'The product is built.<br /><em>Come and use it.</em>',
		lede: 'The demo runs without signing in. Judge the software itself, not the description of it.',
		links: [
			['Try the demo', '/demo'],
			['How it works', '/how-it-works'],
			['The manufacturer deck', '/deck'],
			['Talk to us', '/contact']
		],
		meta: 'kredit.ng · hello@kredit.ng'
	}
];
