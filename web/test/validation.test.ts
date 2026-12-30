import { describe, expect, it } from 'vitest'
import * as z from 'zod'
import { expiryDateMessage, optionalHttpUrl, requiredHttpUrl, requiredMatch, requiredText } from '~/utils/validation'

const firstMessage = (schema: z.ZodType, input: unknown) => schema.safeParse(input).error?.issues[0]?.message

describe('validation messages', () => {
  it.each([
    { name: 'a text never touched', schema: z.string(), input: undefined, want: 'Required' },
    { name: 'an empty text', schema: requiredText(), input: '', want: 'Required' },
    { name: 'a blank text', schema: requiredText(), input: '  ', want: 'Required' },
    { name: 'an empty text with a minimum', schema: z.string().min(8), input: '', want: 'Required' },
    { name: 'a short text', schema: z.string().min(8), input: 'abc', want: 'At least 8 characters' },
    { name: 'a cleared number', schema: z.number().int().min(0), input: undefined, want: 'Required' },
    { name: 'a negative number', schema: z.number().int().min(0), input: -5, want: 'Must be 0 or more' },
    { name: 'a large number', schema: z.number().int().max(365), input: 366, want: 'Must be 365 or less' },
    { name: 'no selection', schema: z.array(z.string()).min(1), input: [], want: 'Required' },
    { name: 'too many values', schema: z.array(z.string()).max(1), input: ['a', 'b'], want: 'At most 1' },
    { name: 'an empty name', schema: requiredMatch(/^\w+$/, 'Invalid name'), input: '', want: 'Required' },
    { name: 'a name with a space', schema: requiredMatch(/^\w+$/, 'Invalid name'), input: 'a b', want: 'Invalid name' },
    { name: 'an email without a domain', schema: z.email(), input: 'alice', want: 'Invalid email' },
    { name: 'an optional email without a domain', schema: z.union([z.literal(''), z.email()]), input: 'alice', want: 'Invalid email' },
    { name: 'an empty URL', schema: requiredHttpUrl(), input: '', want: 'Required' },
    { name: 'a URL without a scheme', schema: requiredHttpUrl(), input: 'example.com', want: 'Invalid URL' },
    { name: 'a URL without a host', schema: requiredHttpUrl(), input: 'https:///x', want: 'Invalid URL' },
    { name: 'a URL of another scheme', schema: optionalHttpUrl(), input: 'ftp://example.com', want: 'Invalid URL' },
    { name: 'an empty optional URL', schema: optionalHttpUrl(), input: '', want: undefined },
    { name: 'a URL', schema: requiredHttpUrl(), input: 'http://localhost:8080/x', want: undefined }
  ])('$name: $want', ({ schema, input, want }) => {
    expect(firstMessage(schema, input)).toBe(want)
  })

  it.each([
    { date: '', want: undefined },
    { date: '2026-12-29', want: 'Date is in the past' },
    { date: '2026-12-30', want: 'Must be after today' },
    { date: '2026-12-31', want: undefined }
  ])('expiry on "$date": $want', ({ date, want }) => {
    expect(expiryDateMessage(date, new Date('2026-12-30T12:00:00Z'))).toBe(want)
  })
})
