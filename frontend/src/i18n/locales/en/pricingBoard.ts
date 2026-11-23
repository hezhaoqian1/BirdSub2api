export default {
  pricingBoard: {
    title: 'Pricing',
    loading: 'Loading prices…',
    loadFailed: 'Could not load prices. Refresh to try again.',
    empty: 'No groups on sale yet',
    noSearchResult: 'No model matches. Try another keyword.',
    anonymousHint: 'Sign in to see your exclusive groups and personal rates',
    copy: 'Copy',
    copyModel: 'Copy model name {model}',
    mast: {
      issueLine1: 'Price board',
      issueLine2: '$ credit per 1M tokens',
      navLabel: 'Site navigation'
    },
    discount: {
      eyebrow: 'vs official price',
      unit: 'off',
      note: 'pay {pct}% of list'
    },
    cover: {
      eyebrow: 'Price board',
      unit: '$ credit per 1M tokens',
      headlineLead: 'Same models,',
      headlineBefore: 'up to',
      headlinePlain: 'clear prices',
      deck: '¥1 buys ${credit} of credit, and each call deducts the official price × the group rate. The prices below are the credit deducted per 1M tokens, with the official price struck through and the real discount stamped on each group.',
      factGroups: 'Groups',
      factModels: 'Models',
      factFx: 'Reference FX'
    },
    stage: {
      title: 'How the discount adds up',
      titleAlt: 'Worked example',
      pickLabel: 'Pick an example',
      official: 'Official',
      ours: 'Billed',
      oursNote: 'from your credit',
      paid: 'Paid',
      paidWhat: '¥1 buys ${credit} of credit, so in CNY',
      outputPerM: 'output, per 1M tokens',
      customRate: 'Custom rate',
      drag: 'Drag the rate',
      more: '{pct}% above official',
      noteTitle: 'Lower rate, bigger discount',
      noteUsd: '¥1 buys ${credit} of credit here, while an official $1 costs ¥{fx}. You pay rate ÷ FX of the official price: {rate} ÷ {fx} → {result}.',
      noteCny: 'Chinese models are listed in CNY and billed as the same number in $ credit, so a rate of {rate} → {result}.'
    },
    ticker: {
      lowest: '{vendor} up to',
      topupBefore: '¥1 buys',
      topupAfter: 'credit',
      groupsBefore: 'Now selling',
      groupsAfter: 'groups'
    },
    filters: {
      vendorLabel: 'Filter by model family',
      all: 'All',
      other: 'Other',
      searchLabel: 'Search models',
      searchPlaceholder: 'Search models, e.g. gpt-6.2-sol',
      viewLabel: 'View',
      byGroup: 'By group',
      byModel: 'Compare by model',
      unitLabel: 'Price unit',
      unitCredit: '$ credit',
      unitCreditTitle: 'Credit deducted, the same number as your balance and usage log',
      unitCny: '¥ paid',
      unitCnyTitle: 'Converted to CNY at ¥1 = ${credit} of credit; official prices use the reference FX'
    },
    route: {
      metaUsd: '{n} groups · ¥1 buys ${credit} of credit; official prices are in USD, discounts use $1 ≈ ¥{fx}',
      metaCny: '{n} groups · ¥1 buys ${credit} of credit; official prices are already in CNY, so the rate is the discount',
      metaModels: '{n} models · prices are input / output, {sym} per 1M tokens',
      best: 'Best',
      jumpLabel: 'Jump to a {vendor} group'
    },
    group: {
      rate: 'Rate ×{rate}',
      modelCount: '{n} models',
      userRate: 'Your personal rate',
      exclusive: 'Exclusive',
      subscription: 'Subscription',
      peak: 'Peak {start}–{end}: rate ×{mult} more',
      listPrice: 'List price',
      byRate: 'billed by rate'
    },
    table: {
      model: 'Model',
      input: 'Input',
      output: 'Output',
      cacheRead: 'Cache hit',
      unit: '{sym} / 1M',
      expand: 'Show {n} more models ↓',
      collapse: 'Show less ↑'
    },
    chips: {
      ownDiscountTitle: 'This model is billed from a lower base price here',
      peak: 'Peak ×{mult}',
      peakTitle: '{zone} {windows}: billed at {mult}×',
      beijingTime: 'Beijing time',
      longContext: 'Long context',
      longContextTitle: 'Input {label} tokens in one request: input {input} / output {output}',
      aliases: '+{n} same-price aliases'
    },
    image: {
      resolution: '{size} resolution',
      perImage: '/ image',
      models: 'Image models',
      otherModels: 'Also serves image / video models (not priced by the table above; see your usage log)',
      stampEyebrow: 'Images',
      stampValue: 'Per',
      stampUnit: 'image',
      stampLabel: 'Images are billed per image'
    },
    compare: {
      official: 'Official',
      listPrice: 'list',
      lowest: 'Lowest here · {group}',
      groupCount: '{n} groups'
    },
    notes: {
      howTitle: 'How billing works',
      howBody: '¥1 tops up ${credit} of credit. Each call deducts official unit price × usage × group rate; the $ prices in the tables are that deduction per 1M tokens, the same figure you see in your usage log.',
      fee: 'A {fee}% payment fee is charged separately.',
      mathTitle: 'How the discount is calculated',
      mathBody: 'Both columns say $, but ours is credit that costs ¥1 per ${credit}, while an official $1 costs the exchange rate, taken here as $1 ≈ ¥{fx}. So for USD-priced models: discount = rate ÷ FX. Chinese models are listed in CNY and billed as the same number of credit, so the rate itself is the discount.',
      caveatTitle: 'Exceptions',
      caveatBody: 'Models marked Peak are billed at the stated multiple during peak hours. Models marked Long context cost more once a single request passes the input threshold. Cache writes are priced separately. Your usage log is the source of truth.'
    },
    cta: {
      title: 'Pick a group, create a key, start calling.',
      note: 'Pay as you go',
      register: 'Sign up and start',
      login: 'Sign in and start'
    }
  }
}
