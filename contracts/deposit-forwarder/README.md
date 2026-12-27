# BirdDepositHub（BSC USDT 充值归集合约）

每个用户一个专属充值地址（CREATE2 提前算好，不用先部署）。用户把 USDT 打到这个地址后，
由「手续费小钱包」发一笔交易，把钱归集到冷钱包。**钱只能去冷钱包，任何人都改不了去向。**

只用于 BSC 主网（chain id 56）。合约不可升级。

## 三个角色

| 角色 | 是什么 | 能做什么 | 不能做什么 |
| --- | --- | --- | --- |
| 冷钱包收款地址 `TREASURY` | 部署时写死，永远改不了 | 收到所有归集和救援的钱；也能自己调用 `rescue*`（暂停时也行） | 不能做任何管理操作 |
| 管理员 `OWNER` | 部署时指定，可两步移交（`transferOwnership` → `acceptOwnership`） | 增删 Operator、管理代币白名单、暂停/恢复、调用 `rescue*`（钱照样只去 `TREASURY`） | 改不了 `TREASURY`，也无法把钱转到别处 |
| 手续费小钱包 Operator | 由 OWNER 用 `setOperator` 授权，只需放少量 BNB 付 gas | 调用 `sweepERC20` / `sweepERC20Batch`（以及 `sweepNative*`）触发归集 | 私钥泄露也转不走钱；暂停时不能归集；默认只能归集白名单里的代币 |

- 想换冷钱包 = 重新部署一个新 Hub，所有用户的充值地址都会变。选冷钱包地址要慎重。
- 合约不禁止 `OWNER` 和 `TREASURY` 用同一个地址，但建议分开。

## 部署

需要 Foundry（已验证版本：forge 1.11.0；编译器锁定 solc 0.8.24，见 `foundry.toml`）。

脚本 `script/Deploy.s.sol`（合约名 `DeployBirdDepositHub`）读取这些环境变量：

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `TREASURY_ADDRESS` | 是 | 冷钱包收款地址 |
| `INITIAL_OWNER` | 是 | 管理员地址 |
| `EXPECTED_HUB_ADDRESS` | 否 | 填了以后，预测出的 Hub 地址对不上就在发交易前直接失败 |
| `DEPLOY_SALT` | 否 | 默认 `keccak256("birdapi:deposit-hub:v1")` |
| `CREATE2_DEPLOYER` | 否 | 默认 `0x4e59b44847b379578588920cA78FbF26c0B4956C`；改了就必须同时给 `forge script` 加 `--create2-deployer <地址>` |
| `INITIAL_OPERATOR` / `INITIAL_ALLOWED_TOKEN` | 否 | 只有发交易的钱包本身就是 OWNER 时才能用；否则整个脚本在模拟阶段报 `OnlyOwner()`，一笔交易都不会发 |

脚本的实际行为：

- 通过确定性 CREATE2 工厂（上面那个默认地址，BSC 主网上已存在）部署 Hub。
  Hub 地址 = `CREATE2(工厂, DEPLOY_SALT, keccak256(Hub 字节码 ++ abi.encode(TREASURY, INITIAL_OWNER)))`，
  **与谁发交易、nonce 都无关**，所以部署可以用任意一个只放了少量 BNB 的小钱包。
- 目标地址已经有合约时不会重复部署，只做校验，可以放心重跑。
- 部署后自动校验（地址、`TREASURY`、`OWNER`、白名单已开启、未暂停等），任何一项不对就报错。
- 最后输出 `hub` 地址和 `receiverInitCodeHash`，后端配置要用。

```bash
cd contracts/deposit-forwarder
export BSC_RPC=https://bsc-dataseed.bnbchain.org
export TREASURY_ADDRESS=0x<冷钱包地址>
export INITIAL_OWNER=0x<管理员地址>

# 1) 先模拟：不加 --broadcast，不花钱，只看输出里的 hub 地址
forge script script/Deploy.s.sol:DeployBirdDepositHub --rpc-url $BSC_RPC

# 2) 确认后再真正部署（把上一步的 hub 地址填进去做保险）
export EXPECTED_HUB_ADDRESS=0x<上一步输出的 hub 地址>
forge script script/Deploy.s.sol:DeployBirdDepositHub --rpc-url $BSC_RPC --broadcast --ledger
```

签名用 `--ledger`（硬件钱包）或 `--account <名字>`（先用 `cast wallet import` 存成加密 keystore）。
不要把私钥写进命令行、脚本或任何文件。

## 部署后 OWNER 要做的两件事

用 OWNER 的钱包签名：

```bash
export HUB=0x<hub 地址>

# 授权手续费小钱包
cast send $HUB "setOperator(address,bool)" 0x<手续费小钱包地址> true --rpc-url $BSC_RPC --ledger

# 把 BSC USDT 加入白名单
cast send $HUB "setTokenAllowed(address,bool)" 0x55d398326f99059fF775485246999027B3197955 true --rpc-url $BSC_RPC --ledger

# 可选：也收 USDC 的话，把 BSC USDC 一起加入白名单（以后再加也行）
cast send $HUB "setTokenAllowed(address,bool)" 0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d true --rpc-url $BSC_RPC --ledger
```

后台勾选了某个币种、合约白名单里却没有它时：充值照常入账，但自动归集会整体暂停并推送告警，
补上白名单后自动恢复。

## 读回核对

```bash
cast call $HUB "TREASURY()(address)" --rpc-url $BSC_RPC
cast call $HUB "initCodeHash()(bytes32)" --rpc-url $BSC_RPC
cast call $HUB "owner()(address)" --rpc-url $BSC_RPC
cast call $HUB "isOperator(address)(bool)" 0x<手续费小钱包地址> --rpc-url $BSC_RPC
cast call $HUB "isTokenAllowed(address)(bool)" 0x55d398326f99059fF775485246999027B3197955 --rpc-url $BSC_RPC
cast call $HUB "paused()(bool)" --rpc-url $BSC_RPC
```

后端里的 `initCodeHash` **必须用链上读回来的值**，不要抄测试向量里的（它跟 `TREASURY` 和编译结果绑定）。

## 跑测试

```bash
forge build
forge test -vv          # 24 个：原套件 23 个 + 测试向量 1 个
forge test --gas-report
```

- `forge test` 会重新生成 `backend/internal/cryptodeposit/testdata/create2_vectors.json`
  （Go 后端用的地址测试向量）。内容是确定的；如果重跑后这个文件变了，说明合约字节码变了。
- `abi/BirdDepositHub.json` 重新导出：`forge inspect BirdDepositHub abi --json > abi/BirdDepositHub.json`
- 不需要 `lib/`：合约、测试、脚本都没有外部依赖。

## 必须知道的几件事

- **Hub 部署之后不要再改 `src/BirdDepositHub.sol`，连注释也不要改。** 编译器会把源码的哈希写进字节码，
  改一个字 `initCodeHash()` 就变，Hub 地址和所有充值地址跟着变。`foundry.toml` 里的编译设置和
  `remappings = []` 同理，不要动。
- BSC 上的 USDT 是 **18 位小数**（不是 6 位）。
- 余额为 0 时 `sweepERC20` 不报错、直接返回 0，也不会有事件；后端要看 `DepositSweptERC20` 事件，
  不能只看交易成功。
- OWNER / 冷钱包用 `rescueERC20` 取走的钱发的是 `Rescued` 事件，不是 `DepositSweptERC20`。
- gas 参考（本地链实测，真实 USDT 会略有出入）：部署 Hub 约 241 万；某个充值地址第一次归集
  （顺带部署它的收款合约）约 43–45 万；之后每次归集约 5.6 万。

## 来源

合约源自 [kiss-kedaya/sub2api](https://github.com/kiss-kedaya/sub2api) 的 `contracts/evm-forwarder`
（v1 不可升级版，源文件 SPDX 标注 MIT，上游提交 `f99591005d45`）。仅做改名
（`KedayaDepositHub` → `BirdDepositHub`、`KedayaDepositReceiver` → `BirdDepositReceiver`、
盐前缀 `kedaya:deposit:v1:` → `birdapi:deposit:v1:`），逻辑未改。
