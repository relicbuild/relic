import * as z from 'zod'

export const requiredMessage = 'Required'
export const invalidUrlMessage = 'Invalid URL'
export const alreadyExistsMessage = 'Already exists'

const httpUrl = /^https?:\/\/[^\s/]\S*$/

function isEmpty(input: unknown): boolean {
  return input === undefined || input === null || input === '' || Number.isNaN(input) || (Array.isArray(input) && input.length === 0)
}

// validationMessage is the message of a failed check that names none.
export function validationMessage(issue: z.core.$ZodRawIssue): string {
  if (isEmpty(issue.input)) {
    return requiredMessage
  }
  switch (issue.code) {
    case 'too_small':
      return issue.origin === 'string' ? `At least ${issue.minimum} characters` : issue.origin === 'array' ? `At least ${issue.minimum}` : `Must be ${issue.minimum} or more`
    case 'too_big':
      return issue.origin === 'string' ? `At most ${issue.maximum} characters` : issue.origin === 'array' ? `At most ${issue.maximum}` : `Must be ${issue.maximum} or less`
    case 'invalid_format':
      return issue.format === 'email' ? 'Invalid email' : issue.format === 'url' ? invalidUrlMessage : 'Invalid format'
    case 'invalid_type':
      return issue.expected === 'int' ? 'Must be a whole number' : 'Invalid value'
    default:
      return 'Invalid value'
  }
}

// requiredText is a text that is not empty or blank.
export function requiredText() {
  return z.string().trim().min(1)
}

// requiredMatch is a text that is not empty and matches pattern, or fails with invalid.
export function requiredMatch(pattern: RegExp, invalid: string) {
  return z.string().min(1).regex(pattern, invalid)
}

// httpUrlMessage is what is wrong with a required http or https URL, if anything.
export function httpUrlMessage(url = ''): string | undefined {
  if (!url) {
    return requiredMessage
  }
  return httpUrl.test(url) && URL.canParse(url) ? undefined : invalidUrlMessage
}

// requiredHttpUrl is an http or https URL.
export function requiredHttpUrl() {
  return z.string().min(1).refine(url => !httpUrlMessage(url), invalidUrlMessage)
}

// optionalHttpUrl is an http or https URL, or empty.
export function optionalHttpUrl() {
  return z.string().refine(url => !url || !httpUrlMessage(url), invalidUrlMessage)
}

// expiryDateMessage is what is wrong with a YYYY-MM-DD date at whose start (UTC) something expires, if anything.
export function expiryDateMessage(date: string, now = new Date()): string | undefined {
  const today = now.toISOString().slice(0, 10)
  if (!date || date > today) {
    return undefined
  }
  return date === today ? 'Must be after today' : 'Date is in the past'
}

const firstField = [
  'input:not([type="hidden"], [type="radio"], [type="checkbox"])',
  'textarea',
  'button[aria-haspopup="listbox"]:not([role="combobox"])'
].map(field => `form ${field}:not([disabled], [readonly], [aria-hidden="true"])`).join()

// focusFirstField moves the focus of an opening dialog to its form's first text field or searchable select.
export function focusFirstField(event: Event) {
  const field = (event.target as HTMLElement | null)?.querySelector<HTMLElement>(firstField)
  if (field) {
    event.preventDefault()
    field.focus()
  }
}
