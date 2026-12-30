import type { ShallowRef } from 'vue'
import type { Form } from '@nuxt/ui'

type ErrorTarget = Pick<Form<object>, 'setErrors'>

// useSaveFailure reports a failed save: under field when the name is taken, else in a toast.
export function useSaveFailure(form: Readonly<ShallowRef<ErrorTarget | null>>, field: string) {
  const toast = useToast()
  return (title: string, error: unknown) => {
    if (isAlreadyExists(error)) {
      form.value?.setErrors([{ name: field, message: alreadyExistsMessage }], field)
      return
    }
    toast.add({ title, description: relicErrorMessage(error, ''), color: 'error' })
  }
}
