import { describe, expect, it } from 'vitest'
import {
  confirmationPercent,
  estimateCredit,
  estimatedMinutes,
  formatCredit,
  formatToken,
  shortHash,
  trimDecimals,
} from '../cryptoDeposit'

describe('USDT deposit display helpers', () => {
  it('estimates the credit at the site rate, to the cent', () => {
    expect(estimateCredit('10', '6.65')).toBe(66.5)
    expect(estimateCredit('100', '6.65')).toBe(665)
    expect(estimateCredit('25.123456', '6.65')).toBe(167.07)
    expect(estimateCredit('0.01', '6.65')).toBe(0.07)
  })

  it.each(['', 'abc', '-5', '0'])('estimates nothing for the amount %j', (amount) => {
    expect(estimateCredit(amount, '6.65')).toBe(0)
  })

  it('estimates nothing without a usable rate', () => {
    expect(estimateCredit('10', '')).toBe(0)
    expect(estimateCredit('10', '0')).toBe(0)
  })

  it('shows token amounts with their own precision and never rounds them up', () => {
    expect(formatToken('10')).toBe('10')
    expect(formatToken('1234567.5')).toBe('1,234,567.5')
    expect(formatToken('123.456789012345678')).toBe('123.456789')
    expect(formatToken('0.999999999')).toBe('0.999999')
    expect(formatToken('35.623456', 2)).toBe('35.62')
    expect(formatToken('')).toBe('0')
    expect(trimDecimals('6.6500', 4)).toBe('6.65')
    expect(trimDecimals('7', 4)).toBe('7')
  })

  it('shows balance amounts with two decimals', () => {
    expect(formatCredit('66.5')).toBe('66.50')
    expect(formatCredit(1234.5)).toBe('1,234.50')
    expect(formatCredit(undefined)).toBe('0.00')
    expect(formatCredit('not a number')).toBe('0.00')
  })

  it('shortens hashes but leaves short values alone', () => {
    expect(shortHash('0x60ebbba400bd7677a02f40db2f664f5f995fecaf0b43680755a25df84cd6e35d')).toBe('0x60eb…e35d')
    expect(shortHash('0x1234')).toBe('0x1234')
    expect(shortHash(null)).toBe('')
  })

  it('keeps confirmation progress between 0 and 100', () => {
    expect(confirmationPercent(0, 15)).toBe(0)
    expect(confirmationPercent(7, 15)).toBe(47)
    expect(confirmationPercent(40, 15)).toBe(100)
    expect(confirmationPercent(3, 0)).toBe(0)
  })

  it('never promises an arrival time under a minute', () => {
    expect(estimatedMinutes(23)).toBe(1)
    expect(estimatedMinutes(61)).toBe(2)
    expect(estimatedMinutes(0)).toBe(1)
  })
})
