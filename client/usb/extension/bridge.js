// Joins the USB devices of this PC to the desktop whose screen this page shows.
//
// The program corral-desk-usb on this PC says which devices may go, and speaks the
// usbredir protocol for them. Corral's /api/usb is the USB port of the desktop. This
// opens both and passes the bytes on. The browser sends the person's sign-in with the
// connection to the server, so the PC never has it, and all devices come back when the
// page is closed, reloaded, or shows something else.

(() => {
  const local = 'ws://127.0.0.1:7017';
  const again = 5000; // milliseconds until a device that did not work is tried again

  // The desktop on the screen, from Corral's address: #sel=vm:/context/ns/name&tab=console
  // A desktop of another Corral server (it has a name before the first slash) has none.
  function desktop() {
    const params = new URLSearchParams(location.hash.slice(1));
    const at = /^vm:\/([^/]*)\/([^/]+)\/([^/]+)$/.exec(params.get('sel') || '');
    if (!at || params.get('tab') !== 'console') return '';
    const [context, ns, name] = at.slice(1).map(encodeURIComponent);
    return `${ns}/${name}${context ? `?context=${context}` : ''}`;
  }

  let target = '';
  let list = null; // the connection that says what is plugged in
  let offered = [];
  const joined = new Map(); // by port and serial: {stop, state}

  // For tests, and for a page that wants to show it.
  const show = () => {
    const states = offered.map((d) => ({ usb: d.id, name: d.name, state: joined.get(d.port + d.serial)?.state || 'waits' }));
    document.documentElement.dataset.deskUsb = JSON.stringify(states);
  };

  function join(device) {
    const key = device.port + device.serial;
    const entry = { state: 'connects' };
    const server = new WebSocket(`${location.origin.replace(/^http/, 'ws')}/api/usb/${target}`);
    let pc;
    let over = false;
    entry.stop = (why = '') => {
      if (over) return;
      over = true;
      server.close();
      pc?.close();
      entry.state = why || 'ended';
      // It stays on the map for a while, so a refusal is not asked again at once.
      setTimeout(() => { if (joined.get(key) === entry) joined.delete(key); sync(); }, why ? again : 0);
      show();
    };
    server.binaryType = 'arraybuffer';
    // The server first says in one line of JSON whether it reached the desktop.
    let head = [];
    server.onmessage = ({ data }) => {
      let bytes = typeof data === 'string' ? new TextEncoder().encode(data) : new Uint8Array(data);
      if (head) {
        const end = bytes.indexOf(10);
        head.push(...(end < 0 ? bytes : bytes.subarray(0, end)));
        if (end < 0) return;
        const { error } = JSON.parse(new TextDecoder().decode(new Uint8Array(head)) || '{}');
        head = null;
        if (error) { entry.stop(error); return; }
        bytes = bytes.slice(end + 1);
        const early = bytes.length ? [bytes] : [];
        pc = new WebSocket(`${local}/device/${device.port}`);
        pc.binaryType = 'arraybuffer';
        pc.onopen = () => { early.splice(0).forEach((b) => pc.send(b)); entry.state = 'in the desktop'; show(); };
        pc.onmessage = (m) => server.send(m.data);
        pc.onclose = () => entry.stop('the PC took it back');
        entry.pass = (b) => (pc.readyState === WebSocket.OPEN ? pc.send(b) : early.push(b));
        return;
      }
      entry.pass(bytes);
    };
    server.onclose = () => entry.stop('the server closed the connection');
    joined.set(key, entry);
  }

  function sync() {
    const now = desktop();
    if (now !== target) {
      target = now;
      for (const entry of joined.values()) entry.stop();
      joined.clear();
    }
    if (!target) {
      list?.close();
      list = null;
      offered = [];
    } else if (!list) {
      const socket = new WebSocket(`${local}/devices`);
      list = socket;
      socket.onmessage = ({ data }) => { offered = JSON.parse(data); sync(); };
      socket.onclose = () => { if (list === socket) setTimeout(() => { if (list === socket) { list = null; sync(); } }, again); };
    }
    const here = new Set(offered.map((d) => d.port + d.serial));
    for (const [key, entry] of joined) if (!here.has(key)) entry.stop();
    for (const d of offered) if (!joined.has(d.port + d.serial)) join(d);
    show();
  }

  // Corral changes the address without an event, so look.
  setInterval(() => { if (desktop() !== target) sync(); }, 500);
  sync();
})();
