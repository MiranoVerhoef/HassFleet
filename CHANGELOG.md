# Changelog

## 0.2.0

- Two-factor sign-in is required: set up an authenticator app during first-run setup, or at the first login after upgrading. Comes with 10 single-use recovery codes.
- Passkeys: sign in with fingerprint, face, device PIN or a security key, added under Settings › Security. Needs HTTPS.
- First-run setup asks for the setup code printed in the HassFleet log, so nobody else can claim a new install.
- Settings › Security: new recovery codes, replace the authenticator, manage passkeys, log out other sessions. These, and changing the password, ask for the password and a code again.
- Sessions end after 30 minutes idle or 12 hours, and use a `__Host-` cookie over HTTPS. Failed sign-ins are rate limited.
- Activity records who did what and from which address, including sign-ins, failed attempts and logouts.
- Stricter security headers (Content-Security-Policy, HSTS over HTTPS and more).

## 0.1.2

- Instance page: double-click an instance (or choose Details in its menu) for version, updates, Repairs, system details, connection details and recent activity.
- Open Home Assistant from the instance menu and the instance page, using the instance's external or internal URL.
- Light, dark or follow-system theme, switched from the top bar or under Settings › Appearance.
- The instance menu opens next to its button instead of in the top-left corner.
- App store icon and logo for both apps.
- Connector: also reports the external and internal URL, time zone, number of integrations and entities, OS and Supervisor version, host name and disk usage. Update the connector on each instance to see these.

## 0.1.1

- The connect step of the Add instance wizard now shows the address connectors dial, with a Change button that saves a new address and issues a fresh key.
- The connector address accepts a domain or IP without a port (the control port is added) and strips a pasted URL; a warning appears for localhost.
- Copy buttons work when the dashboard is opened over plain HTTP.

## 0.1.0

First version.

- Fleet dashboard in Home Assistant style: status, version, updates, Repairs and last backup per instance.
- Install selected updates per instance, with a backup first where Home Assistant supports it.
- Guided first-run setup and a guided Add instance wizard that waits until the instance is online.
- Three ways to connect an instance: Home Assistant app (no token), Docker connector, or direct URL + token.
- Connectors dial out to the manager over TLS with a pinned certificate; only a fixed list of operations is allowed.
- Activity log, settings, password change.
