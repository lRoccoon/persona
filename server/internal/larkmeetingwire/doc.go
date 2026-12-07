// Package larkmeetingwire is the contract between the extension manager (internal/extmgr), the bot port
// (internal/botport), the Feishu bot client (internal/modules/lark/feishubot), and the Lark meeting session module.
//
// It defines typed identifiers, event payloads, meeting API response shapes, the credential-redacting realtime
// endpoint handle, and pure payload decoders with no I/O (docs/server/architecture.md "Contract packages").
//
//persona:layer contract
package larkmeetingwire
