import { createApp, h, ref } from 'vue'
import { requestGreeting } from './request'

createApp({
  setup() {
    const message = ref('')
    async function greet(event) {
      message.value = await requestGreeting(event)
    }
    return () => [
      h('form', { onSubmit: greet }, [
        h('label', { for: 'name' }, 'Your name'),
        h('div', [
          h('input', { required: true, minlength: 2, maxlength: 60, id: 'name', name: 'name', placeholder: 'Ranger' }),
          h('button', 'Say hello')
        ])
      ]),
      h('output', { 'aria-live': 'polite' }, message.value)
    ]
  }
}).mount('#greeting')
