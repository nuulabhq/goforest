import React, { useState } from 'react'
import { createRoot } from 'react-dom/client'
import { requestGreeting } from './request'

function Greeting() {
  const [message, setMessage] = useState('')
  return <>
    <form onSubmit={async event => setMessage(await requestGreeting(event))}>
      <label htmlFor="name">Your name</label>
      <div>
        <input required minLength={2} maxLength={60} id="name" name="name" placeholder="Ranger" />
        <button>Say hello</button>
      </div>
    </form>
    <output aria-live="polite">{message}</output>
  </>
}

createRoot(document.getElementById('greeting')).render(<Greeting />)
