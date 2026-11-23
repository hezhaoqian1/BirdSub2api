export default {
  pricingBoard: {
    title: '模型价格',
    loading: '价格加载中…',
    loadFailed: '价格加载失败，请稍后刷新重试',
    empty: '暂无在售分组',
    noSearchResult: '没有匹配的模型，换个关键词试试。',
    anonymousHint: '登录后可查看你的专属分组与专属倍率',
    copy: '复制',
    copyModel: '复制模型名 {model}',
    mast: {
      issueLine1: 'Price board',
      issueLine2: '模型价格 · $ / 百万 tokens',
      navLabel: '站点导航'
    },
    discount: {
      eyebrow: '相当于官方',
      unit: '折',
      note: '省 {pct}%'
    },
    cover: {
      eyebrow: 'Price board / 模型价格',
      unit: '$ 额度 / 百万 tokens',
      headlineLead: '官方同款模型',
      headlineBefore: '低至',
      headlinePlain: '明码标价',
      deck: '充 ¥1 得 ${credit} 额度，每次调用按「官方价 × 分组倍率」扣额度。下面的价格就是每百万 tokens 实际扣掉的额度（$），旁边划掉的是官方价，印章上是折算下来相当于官方几折。',
      factGroups: '在售分组',
      factModels: '可用模型',
      factFx: '参考汇率'
    },
    stage: {
      title: '折扣怎么算出来的',
      titleAlt: 'How it adds up',
      pickLabel: '选一个例子',
      official: '官方价',
      ours: '本站价',
      oursNote: '从额度里扣',
      paid: '实付',
      paidWhat: '充 ¥1 得 ${credit} 额度，折成人民币',
      outputPerM: '输出，每百万 tokens',
      customRate: '自定义倍率',
      drag: '拖一下倍率',
      more: '比官方贵 {pct}%',
      noteTitle: '倍率越低，折扣越大',
      noteUsd: '本站充 ¥1 得 ${credit} 额度，官方的 $1 要 ¥{fx}。折扣 = 倍率 ÷ 汇率：{rate} ÷ {fx} → {result}。',
      noteCny: '国产模型官方价是人民币，本站按同样的数字记成 $ 额度，所以倍率 {rate} → {result}。'
    },
    ticker: {
      lowest: '{vendor} 低至',
      topupBefore: '充 ¥1 得',
      topupAfter: '额度',
      groupsBefore: '在售',
      groupsAfter: '个分组'
    },
    filters: {
      vendorLabel: '按模型家族筛选',
      all: '全部',
      other: '其他',
      searchLabel: '搜索模型',
      searchPlaceholder: '搜模型，如 gpt-6.2-sol',
      viewLabel: '查看方式',
      byGroup: '按分组',
      byModel: '按模型比价',
      unitLabel: '价格单位',
      unitCredit: '$ 额度',
      unitCreditTitle: '按扣除的额度显示，和余额、用量明细是同一个数',
      unitCny: '¥ 实付',
      unitCnyTitle: '按充 ¥1 得 ${credit} 额度折成人民币，官方价按参考汇率折算'
    },
    route: {
      metaUsd: '{n} 个分组 · 充 ¥1 得 ${credit} 额度，官方价为美元，折扣按 $1 ≈ ¥{fx} 折算',
      metaCny: '{n} 个分组 · 充 ¥1 得 ${credit} 额度，官方价本身是人民币，倍率即折扣',
      metaModels: '{n} 个模型 · 价格为 输入 / 输出，{sym} 每百万 tokens',
      best: '最低',
      jumpLabel: '跳到 {vendor} 的分组'
    },
    group: {
      rate: '倍率 ×{rate}',
      modelCount: '{n} 个模型',
      userRate: '你的专属倍率',
      exclusive: '专属分组',
      subscription: '订阅',
      peak: '高峰 {start}–{end} 倍率再 ×{mult}',
      listPrice: '官方价',
      byRate: '按倍率计费'
    },
    table: {
      model: '模型',
      input: '输入',
      output: '输出',
      cacheRead: '缓存命中',
      unit: '{sym}/百万',
      expand: '展开其余 {n} 个模型 ↓',
      collapse: '收起 ↑'
    },
    chips: {
      ownDiscountTitle: '这个模型本站按更低的基准价计费',
      peak: '高峰 ×{mult}',
      peakTitle: '{zone} {windows} 按 {mult} 倍计费',
      beijingTime: '北京时间',
      longContext: '长上下文',
      longContextTitle: '单次输入 {label} tokens 时：输入 {input} / 输出 {output}',
      aliases: '+{n} 个同价别名'
    },
    image: {
      resolution: '{size} 分辨率',
      perImage: '/ 张',
      models: '生图模型',
      otherModels: '另含生图 / 视频模型（不按上表计价，以用量明细为准）',
      stampEyebrow: '生图',
      stampValue: '按张',
      stampUnit: '计费',
      stampLabel: '生图按张计费'
    },
    compare: {
      official: '官方价',
      listPrice: '原价',
      lowest: '本站最低 · {group}',
      groupCount: '{n} 个分组'
    },
    notes: {
      howTitle: '怎么扣费',
      howBody: '充值 ¥1 到账 ${credit} 额度。每次调用按「官方单价 × 用量 × 分组倍率」扣额度；表里的本站价（$）就是这样算出来的每百万 tokens 扣费，和用量明细里的金额是同一个口径。',
      fee: '支付通道手续费 {fee}% 另计。',
      mathTitle: '折扣怎么算',
      mathBody: '本站价和官方价都写 $，但本站的 $ 是额度，充 ¥1 就得 ${credit}；官方的 $1 要按汇率付，这里按 $1 ≈ ¥{fx} 算。所以美元计价的模型：折扣 = 倍率 ÷ 汇率。国产模型官方价是人民币，本站按同样的数字记额度，倍率是多少就是几折。',
      caveatTitle: '几个例外',
      caveatBody: '带「高峰」标记的模型在高峰时段按标注的倍数计费；带「长上下文」标记的模型，单次输入超过阈值后单价上调；缓存写入单独计价。实际扣费以用量明细为准。'
    },
    cta: {
      title: '选好分组，建一把 Key 就能用。',
      note: '按量计费，用多少扣多少',
      register: '注册并开始',
      login: '登录并开始'
    }
  }
}
