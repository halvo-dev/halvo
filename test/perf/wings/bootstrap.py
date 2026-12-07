"""Public Livewire form client for the pinned Pelican fixture.

No upstream model, service, source file or config format is linked or imported.
CSRF values, cookies, passwords and keys are kept in memory and never logged.
"""
from html.parser import HTMLParser
import http.cookiejar
import json
import re
import urllib.error
import urllib.parse
import urllib.request

APPLICATION_KEY = re.compile(r"papp_[A-Za-z0-9]{43}")
LIMIT = 4 * 1024 * 1024


class Page(HTMLParser):
    def __init__(self, document):
        super().__init__()
        self.document = document
        self.csrf = None
        self.snapshots = []
        self.forms = []
        self.inputs = []
        self.links = []
        self.actions = []
        self.update_uri = None
        self.copy_payloads = []
        self.feed(document)

    def handle_starttag(self, tag, attributes):
        attrs = dict(attributes)
        for key, value in attrs.items():
            if value and ("clipboard" in value.lower() or "copy" in key.lower()):
                self.copy_payloads.append(value)
        if "data-update-uri" in attrs:
            self.update_uri = attrs["data-update-uri"]
        if tag == "meta" and attrs.get("name") == "csrf-token":
            self.csrf = attrs.get("content")
        if "wire:snapshot" in attrs:
            self.snapshots.append(attrs["wire:snapshot"])
        if "wire:submit" in attrs:
            self.forms.append(attrs["wire:submit"])
        if tag == "input":
            self.inputs.append(attrs)
        if tag == "a" and attrs.get("href"):
            self.links.append(attrs["href"])
        if "wire:click" in attrs:
            self.actions.append(attrs["wire:click"])


class Forms:
    def __init__(self, base):
        self.base = base
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.csrf = None
        self.update_uri = "/livewire/update"

    def url(self, path):
        url = urllib.parse.urljoin(self.base + "/", path)
        if urllib.parse.urlsplit(url).netloc != urllib.parse.urlsplit(self.base).netloc:
            raise RuntimeError("Refusing off-host bootstrap URL")
        return url

    def read(self, request):
        try:
            with self.opener.open(request, timeout=20) as response:
                body = response.read(LIMIT + 1)
        except urllib.error.HTTPError as error:
            # Bodies and headers can carry session data; report the status only.
            raise RuntimeError(f"Pelican bootstrap HTTP {error.code}") from None
        if len(body) > LIMIT:
            raise RuntimeError("Oversized bootstrap response")
        return body

    def reachable(self, path):
        try:
            self.read(self.url(path))
            return True
        except (RuntimeError, urllib.error.URLError, OSError):
            return False

    def get(self, path):
        page = Page(self.read(self.url(path)).decode())
        self.csrf = page.csrf or self.csrf
        self.update_uri = page.update_uri or self.update_uri
        return page

    def call(self, snapshot, method, updates=None, params=None):
        payload = {"_token": self.csrf, "components": [{"snapshot": snapshot, "updates": updates or {}, "calls": [{"path": "", "method": method, "params": params or []}]}]}
        request = urllib.request.Request(self.url(self.update_uri), data=json.dumps(payload).encode(), headers={"Content-Type": "application/json", "Accept": "application/json", "X-Livewire": "true", "Origin": self.base, "X-CSRF-TOKEN": self.csrf or ""})
        return json.loads(self.read(request))

    def xsrf(self):
        for handler in self.opener.handlers:
            if isinstance(handler, urllib.request.HTTPCookieProcessor):
                for cookie in handler.cookiejar:
                    if cookie.name == "XSRF-TOKEN":
                        return urllib.parse.unquote(cookie.value)
        raise RuntimeError("Pelican session has no XSRF cookie")

    def client_call(self, method, path, body=None):
        """Client API with the logged-in session, as the Panel frontend calls it."""
        if not path.startswith("/api/client/"):
            raise RuntimeError("Session calls are limited to the client API")
        data = None if body is None else json.dumps(body).encode()
        headers = {"Accept": "application/json", "Content-Type": "application/json", "Origin": self.base, "Referer": self.base + "/", "X-XSRF-TOKEN": self.xsrf()}
        payload = self.read(urllib.request.Request(self.url(path), data=data, method=method, headers=headers))
        return json.loads(payload) if payload else None

    def application_keys(self):
        return {value for value in copy_values(self.get("/admin/api-keys")) if APPLICATION_KEY.fullmatch(value)}

    def application_key(self, memo):
        """Create one read/write application key through the admin form."""
        before = self.application_keys()
        page = self.get("/admin/api-keys/create")
        snapshot = component(page, "CreateApiKey")
        form = json.loads(snapshot)["data"]["data"][0]
        permissions = sorted(key for key in form if key.startswith("permissions_"))
        if "permissions_all" not in permissions or len(permissions) < 2:
            raise RuntimeError("Pelican API key form changed; review the benchmark fixture")
        updates = {"data." + key: 3 for key in permissions}
        updates["data.memo"] = memo
        effects = self.call(snapshot, "create", updates)["components"][0].get("effects", {})
        if not effects.get("redirect"):
            raise RuntimeError("Pelican application key creation failed")
        created = self.application_keys() - before
        if len(created) != 1:
            raise RuntimeError("Pelican application key not uniquely identifiable")
        return created.pop()

    def login(self, username, password):
        snapshot = component(self.get("/login"), "Login")
        response = self.call(snapshot, "authenticate", {"data.login": username, "data.password": password})
        redirect = response["components"][0].get("effects", {}).get("redirect")
        if not redirect:
            raise RuntimeError("Pelican bootstrap login failed")
        return self.get(redirect)


def component(page, suffix):
    """Return the one Livewire snapshot whose component class ends in suffix."""
    found = [s for s in page.snapshots if json.loads(s)["memo"]["name"].rsplit("\\", 1)[-1] == suffix]
    if len(found) != 1:
        raise RuntimeError("Pelican page layout changed: " + suffix)
    return found[0]


def copy_values(page):
    """Decode literal clipboard values as data; never evaluate server JavaScript."""
    values = set()
    for payload in page.copy_payloads:
        for raw in re.findall(r"JSON\.parse\('((?:\\.|[^'\\])*)'\)", payload):
            try:
                literal = json.loads('"' + raw.replace('"', '\\"') + '"')
                decoded = json.loads(literal)
                if isinstance(decoded, str) and 24 <= len(decoded) <= 256:
                    values.add(decoded)
            except (ValueError, TypeError):
                continue
        for raw in re.findall(r"(?:writeText|copy)\('((?:\\.|[^'\\])*)'", payload):
            try:
                decoded = json.loads('"' + raw.replace('"', '\\"') + '"')
                if isinstance(decoded, str) and 24 <= len(decoded) <= 256:
                    values.add(decoded)
            except ValueError:
                continue
    return values
