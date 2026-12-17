interface Credentials {
  id?: string
  username?: string
  password?: string
  password_set?: boolean
  clear_password?: boolean
}

// Saving and testing must send the same password intent.
export function clickHouseCredentials(form: Credentials) {
  const username = form.username?.trim() || 'default'
  if (form.id && form.password_set && form.clear_password) return { username, clear_password: true }
  if (form.password?.trim()) return { username, password: form.password }
  return { username }
}

export function clickHouseHTTPPort(port: number) {
  return [9000, 9009, 9440].includes(port) ? 8123 : port
}
