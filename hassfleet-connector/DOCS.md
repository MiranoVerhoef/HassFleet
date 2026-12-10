# HassFleet Connector

Connects this Home Assistant to your HassFleet manager, so HassFleet can show
its updates, Repairs and backups and install updates when you ask.

## Setup

1. In HassFleet, click **Add instance** and choose **Home Assistant app**.
2. Copy the connection key it shows.
3. Paste it in the **Configuration** tab of this app, save, and start the app.

HassFleet shows the instance as connected within a few seconds.

## What the connector can do

The connector only answers a fixed set of requests:

- read the Home Assistant version, pending updates, Repairs and backup list
- install updates you selected in HassFleet, with a backup first if you chose that

It cannot control devices, change configuration, call other services or open
a shell. The connection goes out from this instance to HassFleet over TLS, and
the connector checks the manager's certificate against the key you pasted.

## Moving to a new manager or key

Paste a new connection key (HassFleet: instance menu › **New connection key**)
and restart the app.
