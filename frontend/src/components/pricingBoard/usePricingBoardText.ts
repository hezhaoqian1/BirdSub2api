import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { isDiscount, savedPercent, zheNumber } from '@/utils/pricingBoard'

/** 折扣的展示写法：中文用「几折」，其它语言用「省百分之几」。 */
export interface DiscountFigure {
  /** 大号数字：0.21（折）或 97.9%（off）。 */
  value: string
  /** 数字后的单位：折 / off。 */
  unit: string
  /** 印章底栏的补充说明：省 97.9% / pay 2.1% of list。 */
  note: string
}

export function usePricingBoardText() {
  const { t, locale } = useI18n()
  const isZh = computed(() => locale.value.toLowerCase().startsWith('zh'))

  function figure(ratio: number | null | undefined): DiscountFigure | null {
    if (!isDiscount(ratio)) return null
    const saved = savedPercent(ratio)
    const unit = t('pricingBoard.discount.unit')
    if (isZh.value) {
      return { value: zheNumber(ratio) ?? saved, unit, note: t('pricingBoard.discount.note', { pct: saved }) }
    }
    const paid = String(Number((ratio * 100).toFixed(1)))
    return { value: `${saved}%`, unit, note: t('pricingBoard.discount.note', { pct: paid }) }
  }

  return { figure, isZh }
}
