// Signs the phone in to Spotify from the admin's browser (PKCE). The server
// and the phone's network can't see the password; the refresh token goes
// through the server to the phone and isn't stored on the server.
'use strict';
// The installation's own Spotify app: spotify_client_id in the server's configuration.
const CLIENT_ID = document.currentScript.dataset.clientId;
const REDIRECT = location.origin + '/music/callback';
const SCOPES = 'streaming user-read-email user-read-private user-modify-playback-state user-read-playback-state';
const out = document.getElementById('out');
const say = t => { out.textContent = t; };

const base64url = bytes => btoa(String.fromCharCode(...bytes)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const random = () => base64url(crypto.getRandomValues(new Uint8Array(48)));

async function begin(device) {
  const verifier = random(), state = random();
  sessionStorage.setItem('music', JSON.stringify({ device, verifier, state }));
  const challenge = base64url(new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier))));
  location.href = 'https://accounts.spotify.com/authorize?' + new URLSearchParams({
    client_id: CLIENT_ID, response_type: 'code', redirect_uri: REDIRECT, state, scope: SCOPES,
    code_challenge_method: 'S256', code_challenge: challenge, show_dialog: 'true',
  });
}

async function finish() {
  const q = new URLSearchParams(location.search);
  const saved = JSON.parse(sessionStorage.getItem('music') || 'null');
  sessionStorage.removeItem('music');
  history.replaceState(null, '', '/music/callback'); // the code doesn't stay in the address bar
  if (!saved || q.get('state') !== saved.state) return say('This sign-in did not start here. Begin again on the device\'s page.');
  const back = document.getElementById('back');
  back.href = '/device/' + encodeURIComponent(saved.device);
  back.hidden = false;
  if (!q.get('code')) return say('Spotify did not sign you in: ' + (q.get('error') || 'no reason given'));
  say('Signing in…');
  const r = await fetch('https://accounts.spotify.com/api/token', {
    method: 'POST',
    body: new URLSearchParams({
      grant_type: 'authorization_code', code: q.get('code'), redirect_uri: REDIRECT,
      client_id: CLIENT_ID, code_verifier: saved.verifier,
    }),
  });
  const t = await r.json();
  if (!r.ok || !t.refresh_token) return say('Spotify refused: ' + (t.error_description || t.error || r.status));
  const s = await fetch('/device/' + encodeURIComponent(saved.device) + '/music', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ client_id: CLIENT_ID, refresh_token: t.refresh_token }),
  });
  if (s.redirected) return say('You were logged out of this page. Log in, then begin again.');
  say(await s.text());
}

const start = document.getElementById('start');
if (start) start.addEventListener('click', () => begin(start.dataset.device).catch(e => say('Failed: ' + e.message)));
else finish().catch(e => say('Failed: ' + e.message));
