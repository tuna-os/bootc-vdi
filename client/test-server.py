"""The server for the tests: a page that says what the browser sees and gets.
Usage: test-server.py PORT [CERTIFICATE KEY]"""
import http.server
import ssl
import sys

PAGE = b"""<!doctype html><title>Desktops</title>
<body style="margin:0;height:100vh;background:#1c71d8"><script>
const say = (what) => fetch('/say?' + new URLSearchParams(what), {method: 'POST'});
say({page: 1, person: document.cookie || 'nobody'});
const size = () => say({size: innerWidth + 'x' + innerHeight, screen: screen.width + 'x' + screen.height});
addEventListener('resize', size);
size();
document.cookie = 'person=ana; max-age=99999';
localStorage.person = 'ana';
addEventListener('keydown', (e) => say({key: e.key}));
</script>"""


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.end_headers()
        self.wfile.write(PAGE)

    def do_POST(self):
        self.send_response(204)
        self.end_headers()

    def log_message(self, _, *args):
        print(args[0], flush=True)


server = http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), Handler)
if len(sys.argv) > 2:
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(sys.argv[2], sys.argv[3])
    # The handshake is for the thread of the connection, not for the one that accepts.
    server.socket = context.wrap_socket(server.socket, server_side=True, do_handshake_on_connect=False)
server.serve_forever()
