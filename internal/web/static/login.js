document.getElementById('f').onsubmit = async e => {
  e.preventDefault();
  const r = await fetch('/api/login', {method: 'POST', headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({username: u.value, password: p.value})});
  if (r.ok) location.href = '/admin';
  else document.getElementById('err').textContent = (await r.json()).error || 'login failed';
};
