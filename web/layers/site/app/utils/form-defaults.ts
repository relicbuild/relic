// formDefaults are the component props every form has: a field is checked once it changes.
export const formDefaults = {
  form: {
    validateOn: ['input', 'change'] as ('input' | 'change')[]
  }
}
