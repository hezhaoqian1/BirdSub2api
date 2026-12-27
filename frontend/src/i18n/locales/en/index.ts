import upstreamBalance from './upstreamBalance'
import adminAccessKeys from './adminAccessKeys'
import securityAlerts from './securityAlerts'
import mcp from './mcp'
import landing from './landing'
import common from './common'
import dashboard from './dashboard'
import channelMonitorV2 from './channelMonitorV2'
import batchImage from './batchImage'
import pricingBoard from './pricingBoard'
import cryptoDeposit from './cryptoDeposit'
import admin from './admin'
import misc from './misc'

export default {
  upstreamBalance,
  adminAccessKeys,
  securityAlerts,
  mcp,
  ...landing,
  ...common,
  ...dashboard,
  ...channelMonitorV2,
  ...batchImage,
  ...pricingBoard,
  ...cryptoDeposit,
  admin,
  ...misc,
}
