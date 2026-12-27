export default {
  cryptoDeposit: {
    tab: 'USDT Deposit',
    creditedToast: 'USDT deposit credited: balance +${amount}',
    facts: {
      rate: 'Rate',
      rateValue: '1 {token} = ${rate} balance',
      minInline: 'Min. {amount} {token}',
      etaInline: 'credited in {eta}',
      etaValue: 'about {minutes} min',
      etaWithinMinute: 'under 1 min',
      etaHint: 'Credited automatically after {count} block confirmations'
    },
    steps: {
      choose: {
        title: 'Check the network and token',
        hint: 'When you send from a wallet or withdraw from an exchange, pick the same network and token as here.',
        network: 'Network',
        token: 'Token'
      },
      transfer: {
        title: 'Send to your personal address'
      },
      wait: {
        title: 'Wait for the automatic credit',
        hint: 'A transfer shows up below within seconds. Your balance goes up once the blocks are confirmed; there is nothing else to do.'
      }
    },
    getAddress: {
      title: 'Get your personal deposit address',
      desc: 'One click. Nothing is sent on chain, it costs nothing, and the address does not expire.',
      button: 'Get deposit address',
      loading: 'Generating…'
    },
    address: {
      label: 'Your personal deposit address',
      copy: 'Copy deposit address',
      justSend: 'Just send. There is no order to create and no amount to fill in. The address is yours alone and does not expire, so use it again next time.',
      copied: 'Deposit address copied',
      scan: 'Scan with your wallet or exchange app',
      viewOnExplorer: 'View on block explorer'
    },
    estimate: {
      pay: 'Send',
      get: 'You get about'
    },
    warn: {
      only: 'Send only {token} over {network} ({standard})',
      exchange: 'When withdrawing from an exchange, choose {label} as the withdrawal network.',
      other: 'Only {tokens} is accepted here. Other tokens, or transfers over {others} or any other network, will not arrive and most likely cannot be recovered.',
      min: 'Transfers below {amount} {token} are not credited.'
    },
    records: {
      title: 'Deposit history',
      live: 'Live',
      empty: 'No deposits yet',
      emptyHint: 'A transfer usually shows up here within seconds and is credited once it is confirmed.'
    },
    status: {
      confirming: 'Confirming',
      credited: 'Credited',
      below_min: 'Too small',
      dropped: 'Transaction dropped'
    },
    statusHint: {
      confirming: '{current}/{required} block confirmations, credited automatically when complete',
      below_min: 'Below the minimum deposit, not credited.',
      dropped: 'This transaction could not be verified on chain and was not credited. Contact support if you have questions.'
    },
    lookup: {
      title: 'Sent a transfer but it is not listed?',
      desc: 'Paste the transaction hash (TxID) below. Only transfers into your deposit address are recorded.',
      placeholder: 'Transaction hash starting with 0x, or a block explorer link',
      button: 'Look up',
      found: 'Found it. The transfer is recorded and will be credited once it is confirmed.',
      not_found: 'This transaction cannot be found on chain yet. Check the hash and that the network is BSC, or try again shortly.',
      failed: 'This transaction failed on chain. No funds were moved.',
      no_transfer: 'This transaction does not send USDT to your deposit address. Check the network and the recipient address.'
    },
    maintenance: {
      title: 'USDT deposits are under maintenance',
      desc: 'Deposit addresses cannot be issued or shown right now. Transfers already sent are not affected and will be credited once service resumes.'
    },
    errors: {
      CRYPTO_DEPOSIT_DISABLED: 'USDT deposits are not available',
      CRYPTO_DEPOSIT_UNAVAILABLE: 'USDT deposits are under maintenance, please try again later',
      CRYPTO_DEPOSIT_RATE_LIMITED: 'Too many lookups, please try again in a minute',
      CRYPTO_DEPOSIT_BAD_TX_HASH: 'That is not a valid transaction hash',
      CRYPTO_DEPOSIT_UNKNOWN_CHAIN: 'Unsupported network',
      CRYPTO_DEPOSIT_NODES_BUSY: 'The chain nodes did not answer, please try again shortly',
      CRYPTO_DEPOSIT_ADDRESS_LIMIT: 'No more new deposit addresses today, please try again tomorrow or contact support',
      CRYPTO_DEPOSIT_ERROR: 'The USDT deposit service failed, please try again later'
    },
    admin: {
      title: 'USDT Deposits',
      description: 'Personal deposit addresses, forwarding to the cold wallet, and settings',
      notConfigured: {
        title: 'USDT deposits are not set up yet',
        desc: 'The deposit contract is not configured on the server (CRYPTO_DEPOSIT_HUB, CRYPTO_DEPOSIT_TREASURY, CRYPTO_DEPOSIT_INIT_CODE_HASH). Until it is, users do not see this feature and the switch below has no effect.'
      },
      stats: {
        today: 'Deposited today',
        count: '{count} deposits',
        total: 'Deposited in total',
        totalHint: '{count} deposits, ${credit} credited',
        unswept: 'Waiting to be forwarded',
        unsweptHint: 'Still in users’ deposit addresses',
        swept: 'Forwarded to the cold wallet',
        sweptHint: 'Fees so far {fee} {symbol}'
      },
      health: {
        title: 'Status',
        on: 'On',
        off: 'Off',
        rate: '1 USDT = ${rate}',
        notSet: 'Not set',
        contract: 'Deposit contract',
        verified: 'Verified',
        unverified: 'Check failed',
        checkedAt: 'Last checked {time}',
        treasury: 'Cold wallet',
        treasuryHint: 'Funds are only ever forwarded here',
        operator: 'Gas wallet',
        operatorMissing: 'No gas wallet key is configured. Deposits are credited as usual, but the funds stay in users’ deposit addresses until you forward them from your own wallet.',
        ready: 'Ready',
        lowGas: 'Low on gas',
        cannotSweep: 'Cannot forward',
        scan: 'Chain scanner',
        scanOk: 'Healthy',
        scanStale: 'Stalled',
        scanIdle: 'Not started',
        scanAt: 'Scanned to block {cursor}, {lag} behind',
        rescanning: 'rescanning, {count} blocks left',
        scannedAt: 'Last scan {time}',
        confirming: '{count} waiting for confirmations'
      },
      problems: {
        no_code: 'There is no contract at the configured address: check the address and the network',
        treasury_mismatch: 'The cold wallet in the contract differs from the one configured on the server',
        init_code_hash_mismatch: 'The contract’s address derivation parameter differs from the one configured on the server',
        derivation_mismatch: 'The contract derives a different deposit address than the server does',
        operator_not_authorized: 'The gas wallet is not authorised by the contract (the owner must call setOperator)',
        token_not_allowed: 'The contract does not allow forwarding {detail} yet (the owner must call setTokenAllowed)',
        paused: 'The contract is paused',
        rpc_unavailable: 'The nodes are unreachable, the contract cannot be checked right now'
      },
      tabs: {
        deposits: 'Deposits',
        sweeps: 'Forwarding',
        addresses: 'Addresses',
        settings: 'Settings'
      },
      deposits: {
        search: 'Search tx hash / address / email',
        allStatuses: 'All statuses',
        time: 'Time',
        user: 'User',
        amount: 'Amount',
        status: 'Status',
        credit: 'Credited',
        forwarded: 'Forwarded',
        tx: 'Transaction',
        swept: 'Forwarded',
        unswept: 'Not yet',
        lookup: 'Record by hash',
        lookupDesc: 'When a user sent a transfer that is not listed, enter its hash here. Any part of it sent to a deposit address is recorded for that address’s owner and then credited by the normal confirmation rules. Nothing is credited directly.',
        lookupFound: 'Recorded {count} transfer(s). They are credited once confirmed.',
        lookupResult: {
          not_found: 'This transaction cannot be found on chain yet. Check the hash and the network.',
          failed: 'This transaction failed on chain.',
          no_transfer: 'This transaction does not send USDT to any deposit address.'
        }
      },
      sweeps: {
        desc: 'Forwarding moves the USDT in users’ deposit addresses into the cold wallet. The gas wallet only pays the fees and cannot take the funds.',
        now: 'Forward now',
        requested: 'Requested. The worker runs it on its next pass',
        unavailable: 'The gas wallet is not configured or not authorised by the contract',
        address: 'Deposit address',
        fee: 'Fee',
        status: {
          sent: 'In progress',
          confirmed: 'Done',
          failed: 'Failed'
        }
      },
      addresses: {
        search: 'Search user ID / email / address',
        total: '{count} addresses',
        address: 'Deposit address',
        count: 'Deposits',
        credited: 'Credited USDT',
        unswept: 'Unforwarded USDT',
        createdAt: 'Issued',
        old: 'Old contract',
        oldHint: 'Issued under an earlier contract and no longer shown to the user'
      },
      settings: {
        basic: 'Basics',
        enabled: 'Accept USDT deposits',
        enabledHint: 'When off, users do not see the feature. Addresses already issued are still watched and transfers to them are credited as usual.',
        creditRate: 'Rate',
        creditRateHint: '1 USDT credits ${rate} of balance',
        minDeposit: 'Minimum deposit (USDT)',
        minDepositHint: 'Smaller transfers are not credited',
        scanInterval: 'Scan interval (seconds)',
        scanIntervalHint: '3–300, default 5',
        addressLimit: 'New addresses per day',
        addressLimitHint: 'Stops mass sign-ups from piling up addresses. Users who have one are not affected. Default 300',
        network: 'Network',
        confirmations: 'Confirmations before crediting',
        confirmationsHint: 'Default {count}. Higher is safer but slower',
        tokens: 'Accepted tokens',
        tokensHint: 'Token contract addresses are compiled into the program and cannot be changed here. A newly ticked token must also be allowed on the contract by its owner wallet (setTokenAllowed); until then deposits are still credited but automatic sweeping pauses.',
        rpc: 'RPC endpoints (one per line)',
        rpcDefault: 'Restore defaults',
        rpcTest: 'Test endpoints',
        rpcHint: 'Endpoints of at least two different providers are needed, three or more are better: a deposit is credited only when two providers confirm it, and the others stand in when one fails. Endpoints listed first are used first.',
        rpcOk: 'OK',
        rpcFail: 'Failed',
        rpcCanScan: 'Can scan',
        rpcCanScanHint: 'Can find new deposits',
        rpcConfirmOnly: 'Confirm only',
        rpcNoScanner: 'No endpoint can scan: new deposits will not be found. Add at least one endpoint marked “Can scan”.',
        rpcOneScanner: 'Only one endpoint can scan: when it has trouble, crediting slows down (nothing is lost, it catches up afterwards). Add another endpoint marked “Can scan”.',
        rpcHead: 'Latest block {block}, {ms} ms',
        rpcNeedTwo: 'Fewer than two providers are reachable: deposits will stay in “Confirming”.',
        sweep: 'Forwarding',
        sweepHint: 'Moves the funds in users’ deposit addresses into the cold wallet. Takes effect only when a gas wallet is configured on the server.',
        sweepAuto: 'Forward automatically',
        sweepAutoHint: 'When off, forwarding only runs when you press “Forward now”',
        sweepMin: 'Minimum amount to forward (USDT)',
        sweepMinHint: 'An address is forwarded once it holds this much',
        sweepMaxFee: 'Fee cap per transaction ({symbol})',
        sweepMaxFeeHint: 'Forwarding waits while the network fee is higher',
        sweepDaily: 'Daily transaction limit',
        sweepDailyHint: 'Keeps a fault from burning through the gas',
        lowGas: 'Low gas alert ({symbol})',
        lowGasHint: 'Alerts when the gas wallet holds less than this',
        saved: 'Settings saved',
        rescan: 'Rescan',
        rescanHint: 'If a deposit seems to be missing, scan a recent stretch of blocks again. Deposits already credited are never credited twice, and new ones keep arriving meanwhile.',
        rescanUnit: 'blocks',
        rescanButton: 'Rescan',
        rescanDone: 'Scheduled: rescanning from block {block}',
        rescanRunning: 'Rescanning, {count} blocks left',
        rescanCancel: 'Cancel rescan',
        rescanCancelled: 'Rescan cancelled'
      }
    }
  }
}
