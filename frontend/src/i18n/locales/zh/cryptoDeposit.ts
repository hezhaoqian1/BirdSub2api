export default {
  cryptoDeposit: {
    tab: 'USDT 充值',
    creditedToast: 'USDT 充值已到账，余额 +${amount}',
    facts: {
      rate: '兑换比例',
      rateValue: '1 {token} = ${rate} 余额',
      minInline: '最低 {amount} {token}',
      etaInline: '{eta}到账',
      etaValue: '约 {minutes} 分钟',
      etaWithinMinute: '1 分钟内',
      etaHint: '{count} 个区块确认后自动到账'
    },
    steps: {
      choose: {
        title: '确认网络和币种',
        hint: '在钱包或交易所里转账（提币）时，网络和币种要选成和这里一样。',
        network: '网络',
        token: '币种'
      },
      transfer: {
        title: '转到你的专属地址'
      },
      wait: {
        title: '等待自动到账',
        hint: '转账后十几秒内会出现在下面。区块确认完成后余额自动增加，不用再做任何操作。'
      }
    },
    getAddress: {
      title: '领取你的专属充值地址',
      desc: '点一下就生成，不上链、不花钱，领一次长期有效。',
      button: '获取充值地址',
      loading: '正在生成…'
    },
    address: {
      label: '你的专属充值地址',
      copy: '复制充值地址',
      justSend: '直接转账就行，不用下单、不用填金额。这个地址只属于你，长期有效，下次充值还转到这里。',
      copied: '充值地址已复制',
      scan: '用钱包或交易所 App 扫码',
      viewOnExplorer: '在区块浏览器查看'
    },
    estimate: {
      pay: '转入',
      get: '预计到账'
    },
    warn: {
      only: '只能通过 {network}（{standard}）转入 {token}',
      exchange: '从交易所提币时，提币网络选 {label}。',
      other: '本站只收 {tokens}。转入别的币种，或者走 {others} 等其他网络，都不会到账，而且很可能找不回来。',
      min: '单笔低于 {amount} {token} 不入账。'
    },
    records: {
      title: '充值记录',
      live: '自动刷新',
      empty: '还没有充值记录',
      emptyHint: '转账后一般十几秒内会出现在这里，区块确认完成后自动到账。'
    },
    status: {
      confirming: '确认中',
      credited: '已到账',
      below_min: '金额过小',
      dropped: '交易已失效'
    },
    statusHint: {
      confirming: '区块确认 {current}/{required}，确认完成后自动到账',
      below_min: '低于最低充值金额，未入账。',
      dropped: '这笔交易没有通过链上核对，没有入账。如有疑问请联系客服。'
    },
    lookup: {
      title: '转了账，但这里没有记录？',
      desc: '把交易哈希（TxID）贴到下面查一下。只有转入你充值地址的交易才会被登记。',
      placeholder: '0x 开头的交易哈希，或区块浏览器链接',
      button: '查询',
      found: '找到了，这笔转账已登记，区块确认完成后自动到账。',
      not_found: '链上暂时查不到这笔交易。请确认哈希是否正确、网络是否为 BSC，或者稍等一会儿再查。',
      failed: '这笔交易在链上执行失败，钱没有转出去。',
      no_transfer: '这笔交易里没有转入你充值地址的 USDT。请核对网络和收款地址。'
    },
    maintenance: {
      title: 'USDT 充值维护中',
      desc: '暂时不能获取或显示充值地址，请稍后再来。已经转出的款项不受影响，恢复后会自动到账。'
    },
    errors: {
      CRYPTO_DEPOSIT_DISABLED: 'USDT 充值暂未开放',
      CRYPTO_DEPOSIT_UNAVAILABLE: 'USDT 充值维护中，请稍后再试',
      CRYPTO_DEPOSIT_RATE_LIMITED: '查询太频繁了，请一分钟后再试',
      CRYPTO_DEPOSIT_BAD_TX_HASH: '这不是一个有效的交易哈希',
      CRYPTO_DEPOSIT_UNKNOWN_CHAIN: '不支持的网络',
      CRYPTO_DEPOSIT_NODES_BUSY: '链上节点暂时没有响应，请稍后再试',
      CRYPTO_DEPOSIT_ADDRESS_LIMIT: '今天新开的充值地址已经发完了，请明天再试或联系客服',
      CRYPTO_DEPOSIT_ERROR: 'USDT 充值服务出错了，请稍后再试'
    },
    admin: {
      title: 'USDT 充值',
      description: '用户专属地址充值、资金归集与参数设置',
      notConfigured: {
        title: 'USDT 充值还没有接好',
        desc: '服务器上还没有设置收款合约（CRYPTO_DEPOSIT_HUB、CRYPTO_DEPOSIT_TREASURY、CRYPTO_DEPOSIT_INIT_CODE_HASH）。设置前这个功能对用户不可见，下面的开关也不会生效。'
      },
      stats: {
        today: '今日充值',
        count: '{count} 笔',
        total: '累计充值',
        totalHint: '{count} 笔，入账 ${credit}',
        unswept: '待归集',
        unsweptHint: '还在用户充值地址里',
        swept: '已归集到冷钱包',
        sweptHint: '累计手续费 {fee} {symbol}'
      },
      health: {
        title: '运行状态',
        on: '已开启',
        off: '已关闭',
        rate: '1 USDT = ${rate}',
        notSet: '未设置',
        contract: '收款合约',
        verified: '校验通过',
        unverified: '校验未通过',
        checkedAt: '最近检查 {time}',
        treasury: '冷钱包',
        treasuryHint: '资金只会归集到这里',
        operator: '归集钱包',
        operatorMissing: '没有配置归集钱包的密钥。充值照常到账，但资金会留在用户的充值地址里，需要你用自己的钱包手动归集。',
        ready: '可归集',
        lowGas: '手续费不足',
        cannotSweep: '暂不能归集',
        scan: '链上扫描',
        scanOk: '正常',
        scanStale: '扫描停滞',
        scanIdle: '尚未开始',
        scanAt: '已扫到区块 {cursor}，落后 {lag} 块',
        rescanning: '重扫中，还剩 {count} 块',
        scannedAt: '最近扫描 {time}',
        confirming: '{count} 笔等待确认'
      },
      problems: {
        no_code: '合约地址上没有合约，请检查地址和网络',
        treasury_mismatch: '合约里的冷钱包地址和服务器设置的不一致',
        init_code_hash_mismatch: '合约的地址生成参数和服务器设置的不一致',
        derivation_mismatch: '按合约算出来的充值地址和服务器算的不一致',
        operator_not_authorized: '归集钱包还没有被合约授权（需要合约所有者执行 setOperator）',
        token_not_allowed: '合约还没有允许归集 {detail}（需要合约所有者执行 setTokenAllowed）',
        paused: '合约处于暂停状态',
        rpc_unavailable: '节点连不上，暂时无法检查合约'
      },
      tabs: {
        deposits: '充值记录',
        sweeps: '归集记录',
        addresses: '用户地址',
        settings: '设置'
      },
      deposits: {
        search: '搜索 交易哈希 / 地址 / 邮箱',
        allStatuses: '全部状态',
        time: '时间',
        user: '用户',
        amount: '金额',
        status: '状态',
        credit: '入账余额',
        forwarded: '归集',
        tx: '交易',
        swept: '已归集',
        unswept: '未归集',
        lookup: '按哈希补登记',
        lookupDesc: '用户转了账但没有记录时，在这里输入交易哈希。系统会把其中转入充值地址的部分登记到对应用户名下，之后仍按正常的区块确认规则入账，不会直接加余额。',
        lookupFound: '已登记 {count} 笔，确认完成后自动入账。',
        lookupResult: {
          not_found: '链上暂时查不到这笔交易，请确认哈希和网络。',
          failed: '这笔交易在链上执行失败。',
          no_transfer: '这笔交易里没有转入任何充值地址的 USDT。'
        }
      },
      sweeps: {
        desc: '归集就是把用户充值地址里的 USDT 转进冷钱包。归集钱包只负责付手续费，转不走资金。',
        now: '立即归集',
        requested: '已提交，后台会在下一轮自动执行',
        unavailable: '归集钱包未配置或未被合约授权',
        address: '充值地址',
        fee: '手续费',
        status: {
          sent: '进行中',
          confirmed: '已完成',
          failed: '失败'
        }
      },
      addresses: {
        search: '搜索 用户 ID / 邮箱 / 地址',
        total: '共 {count} 个地址',
        address: '充值地址',
        count: '充值笔数',
        credited: '累计入账 USDT',
        unswept: '待归集 USDT',
        createdAt: '领取时间',
        old: '旧合约',
        oldHint: '这个地址是在之前的合约下生成的，现在不再展示给用户'
      },
      settings: {
        basic: '基本设置',
        enabled: '开放 USDT 充值',
        enabledHint: '关闭后用户看不到入口。已经发出去的地址仍会继续监听，转进来的钱照常入账。',
        creditRate: '兑换比例',
        creditRateHint: '1 USDT 入账 ${rate} 余额',
        minDeposit: '最低充值（USDT）',
        minDepositHint: '低于这个金额的转账不入账',
        scanInterval: '扫描间隔（秒）',
        scanIntervalHint: '3–300，默认 5',
        addressLimit: '每天最多新开地址数',
        addressLimitHint: '防止批量注册刷地址，已有地址的用户不受影响，默认 300',
        network: '网络',
        confirmations: '入账所需确认数',
        confirmationsHint: '默认 {count}，越大越稳但到账越慢',
        tokens: '接受的币种',
        tokensHint: '合约地址写死在程序里，不能在这里改。新勾选的币种还要用合约管理员钱包在合约上放行（setTokenAllowed），否则充值照常到账，但自动归集会暂停。',
        rpc: '节点地址（每行一个）',
        rpcDefault: '恢复默认',
        rpcTest: '测试节点',
        rpcHint: '至少要有两家不同服务商的节点，建议三家以上：一笔充值要两家都确认才入账，多出来的用来顶替出问题的那家。排在前面的优先使用。',
        rpcOk: '正常',
        rpcFail: '失败',
        rpcCanScan: '可扫描',
        rpcCanScanHint: '能发现新充值',
        rpcConfirmOnly: '仅核对',
        rpcNoScanner: '没有一个节点能扫描：新充值发现不了。请加入至少一个「可扫描」的节点。',
        rpcOneScanner: '只有一个节点能扫描：它一出问题，到账就会变慢（钱不会丢，恢复后自动补上）。建议再加一个「可扫描」的节点。',
        rpcHead: '最新区块 {block}，耗时 {ms} ms',
        rpcNeedTwo: '可用节点不足两家，充值会一直停在「确认中」。',
        sweep: '资金归集',
        sweepHint: '把用户充值地址里的钱转进冷钱包。需要服务器配置了归集钱包才会生效。',
        sweepAuto: '自动归集',
        sweepAutoHint: '关闭后只在你点「立即归集」时执行',
        sweepMin: '最小归集金额（USDT）',
        sweepMinHint: '地址里攒够这么多才归集',
        sweepMaxFee: '单笔手续费上限（{symbol}）',
        sweepMaxFeeHint: '链上手续费超过这个数就先不归集',
        sweepDaily: '每日笔数上限',
        sweepDailyHint: '防止异常时把手续费烧光',
        lowGas: '手续费余额提醒（{symbol}）',
        lowGasHint: '归集钱包余额低于这个数时推送提醒',
        saved: '设置已保存',
        rescan: '重新扫描',
        rescanHint: '怀疑漏了充值时，让系统把最近一段区块再扫一遍。已入账的不会重复入账，重扫期间新充值照常到账。',
        rescanUnit: '个区块',
        rescanButton: '开始重扫',
        rescanDone: '已安排，从区块 {block} 开始重扫',
        rescanRunning: '正在重扫，还剩 {count} 个区块',
        rescanCancel: '取消重扫',
        rescanCancelled: '已取消重扫'
      }
    }
  }
}
