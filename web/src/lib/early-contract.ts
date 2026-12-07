// Shared by the inline preload script and the web client. Keep this file free of imports.
/** The platform and version named by REST requests and the socket's client_hello. MCP forms and links are answered
 *  only to requests matching a connection that declared them (docs/protocol/protocol.md "MCP elicitation"). */
export const CLIENT_PLATFORM = "web";
export const CLIENT_VERSION = "1";
export const CLIENT_HEADERS = ["X-Persona-Client", "X-Jarvis-Client"] as const;

/** Capabilities declared on requests and in client_hello. The hub pushes roster updates to `managers` clients,
 *  keeps rings for `persona_card_ring` clients, and delivers held-message state to `agent_message_hold` clients.
 *  Keep the socket replay features at 4–6 so the store can reuse them without repeating their strings. */
export const CLIENT_FEATURES = ["elicitation", "extension_operations", "extension_auth", "managers", "extension_ui_stream_v1", "persona_contracts_v1", "approval_mirrors", "persona_card_ring", "closeout.markdown.v1", "agent_message_hold", "tool_views", "counts_view", "urgent_call_ring", "feed_full"];

export const MANAGER_HEADER = "X-Persona-Manager";
export const MANAGER_CHOICE_KEY = "persona.currentManager";
/** Where this browser keeps the Developing Persona switch: the moment it was turned on (ISO), absent while off. */
export const DEV_MODE_KEY = "persona.devMode";

// A read fails within this limit (#4492), with room for the hub's 30–40 s cut-offs so its own error can arrive first.
export const READ_TIMEOUT_MS = 45_000;
