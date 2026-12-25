export async function requestGreeting(event) {
  event.preventDefault()
  const name = new FormData(event.currentTarget).get('name')
  try {
    const response = await fetch('/api/greetings/' + encodeURIComponent(name))
    return response.ok ? (await response.json()).message : 'Could not send this greeting. Try a different name.'
  } catch {
    return 'Cannot reach the API. Check your connection and try again.'
  }
}
