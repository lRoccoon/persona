import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { createHash, createHmac } from 'node:crypto';
import {
  DEFAULT_HEARTBEAT_MS,
  DEFAULT_OPENCLAW_WS_URL,
  DEFAULT_OPENCLAW_WS_URL_2,
  OpenClawBridge,
  PersonaHubClient,
  RECORDING_OFF_MESSAGE,
  Rfc6455WebSocket,
  computeReconnectDelayMs,
  formatPreflightReport,
  handleOpenClawRpc,
  isHubRecordingAllowed,
  isWssIpLiteralUrl,
  loadBridgeConfig,
  parseCliArgs,
  runPreflightCheck,
  signOpenClawHeaders,
  unwrapOpenClawEnvelope
} from '../scripts/xiaoyi-openclaw-bridge.mjs';

/** Minimal zero-dependency RFC 6455 mock WebSocket server supporting Ping/Pong and fragmented frames. */
function createMockWsServer({ dropAfterInit = false } = {}) {
  const connections = [];
  const server = http.createServer((_req, res) => {
    res.statusCode = 426;
    res.end('Upgrade Required');
  });

  function encodeServerFrame(opcode, payloadBuf, fin = true) {
    const len = payloadBuf.length;
    const firstByte = (fin ? 0x80 : 0x00) | (opcode & 0x0f);
    let header;
    if (len < 126) {
      header = Buffer.from([firstByte, len]);
    } else if (len < 65536) {
      header = Buffer.alloc(4);
      header[0] = firstByte;
      header[1] = 126;
      header.writeUInt16BE(len, 2);
    } else {
      header = Buffer.alloc(10);
      header[0] = firstByte;
      header[1] = 127;
      header.writeBigUInt64BE(BigInt(len), 2);
    }
    return Buffer.concat([header, payloadBuf]);
  }

  server.on('upgrade', (req, socket) => {
    const key = req.headers['sec-websocket-key'];
    const accept = createHash('sha1').update(`${key}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest('base64');
    socket.write(
      'HTTP/1.1 101 Switching Protocols\r\n' +
      'Upgrade: websocket\r\n' +
      'Connection: Upgrade\r\n' +
      `Sec-WebSocket-Accept: ${accept}\r\n\r\n`
    );

    const conn = {
      url: req.url,
      headers: req.headers,
      socket,
      received: [],
      pings: [],
      waiters: [],
      sendJson(obj) {
        socket.write(encodeServerFrame(0x1, Buffer.from(JSON.stringify(obj), 'utf8')));
      },
      sendFragmentedText(chunks) {
        chunks.forEach((part, idx) => {
          const opcode = idx === 0 ? 0x1 : 0x0;
          const fin = idx === chunks.length - 1;
          socket.write(encodeServerFrame(opcode, Buffer.from(part, 'utf8'), fin));
        });
      },
      closeSocket(code = 1000) {
        try {
          const body = Buffer.allocUnsafe(2);
          body.writeUInt16BE(code, 0);
          socket.write(encodeServerFrame(0x8, body));
        } catch (_) {}
        socket.end();
      },
      waitForMessage(predicate, timeoutMs = 4000) {
        const existing = this.received.find(predicate);
        if (existing) return Promise.resolve(existing);
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => reject(new Error('Timed out waiting for WS message')), timeoutMs);
          test.after(() => clearTimeout(timer));
          this.waiters.push({
            predicate,
            resolve: (msg) => { clearTimeout(timer); resolve(msg); }
          });
        });
      }
    };

    let buf = Buffer.alloc(0);
    socket.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk]);
      while (buf.length >= 2) {
        const opcode = buf[0] & 0x0f;
        const masked = (buf[1] & 0x80) !== 0;
        let payloadLen = buf[1] & 0x7f;
        let offset = 2;
        if (payloadLen === 126) {
          if (buf.length < 4) return;
          payloadLen = buf.readUInt16BE(2);
          offset = 4;
        } else if (payloadLen === 127) {
          if (buf.length < 10) return;
          payloadLen = Number(buf.readBigUInt64BE(2));
          offset = 10;
        }
        const maskLen = masked ? 4 : 0;
        if (buf.length < offset + maskLen + payloadLen) return;
        const mask = masked ? buf.subarray(offset, offset + 4) : null;
        const raw = Buffer.from(buf.subarray(offset + maskLen, offset + maskLen + payloadLen));
        buf = buf.subarray(offset + maskLen + payloadLen);
        if (mask) {
          for (let i = 0; i < raw.length; i++) raw[i] ^= mask[i % 4];
        }
        if (opcode === 0x8) {
          if (socket.writable && !socket.writableEnded) {
            try { socket.write(encodeServerFrame(0x8, Buffer.alloc(0))); } catch (_) {}
            socket.end();
          }
          return;
        }
        if (opcode === 0x9) {
          conn.pings.push(raw.toString('utf8'));
          socket.write(encodeServerFrame(0xA, raw));
          continue;
        }
        if (opcode === 0x1) {
          const parsed = JSON.parse(raw.toString('utf8'));
          conn.received.push(parsed);
          if (dropAfterInit && parsed.msgType === 'clawd_bot_init') {
            conn.closeSocket(1000);
            return;
          }
          for (let i = conn.waiters.length - 1; i >= 0; i--) {
            if (conn.waiters[i].predicate(parsed)) {
              const waiter = conn.waiters.splice(i, 1)[0];
              waiter.resolve(parsed);
            }
          }
        }
      }
    });

    connections.push(conn);
  });

  return {
    server,
    connections,
    async listen() {
      test.after(() => this.close());
      await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
      return `ws://127.0.0.1:${server.address().port}/openclaw/v1/ws/link`;
    },
    async waitForConnections(count, timeoutMs = 4000) {
      const deadline = Date.now() + timeoutMs;
      while (Date.now() < deadline) {
        if (connections.length >= count) return connections[count - 1];
        await new Promise((r) => setTimeout(r, 20));
      }
      throw new Error(`Timed out waiting for ${count} WS connections`);
    },
    async close() {
      for (const c of connections) {
        try { c.socket.destroy(); } catch (_) {}
      }
      await new Promise((resolve) => server.close(resolve));
    }
  };
}

function createMockHubServer({ recordingEnabled = true, rejectAuth = false, waterEnabled = true } = {}) {
  const requests = [];
  let messageSent = false;
  let holdWorking = false;
  let waterToday = 500;

  const server = http.createServer((req, res) => {
    let body = '';
    req.on('data', (chunk) => { body += chunk; });
    req.on('end', () => {
      requests.push({
        method: req.method,
        url: req.url,
        auth: req.headers.authorization,
        protocol: req.headers['x-persona-client-protocol'],
        minHub: req.headers['x-persona-min-hub-protocol'],
        manager: req.headers['x-persona-manager'] || '',
        body
      });
      res.setHeader('Content-Type', 'application/json');
      if (rejectAuth && req.url !== '/api/v1/health') {
        res.statusCode = 401;
        res.end(JSON.stringify({ error: 'unauthorized' }));
        return;
      }
      if (req.url === '/api/v1/health') {
        res.end(JSON.stringify({
          ok: true,
          hub_id: 'hub-test-1',
          hub_name: 'Studio Hub',
          version: '1.0.0',
          features: recordingEnabled ? ['modules', 'module.recording', 'module.voice'] : ['modules', 'module.voice']
        }));
      } else if (req.url === '/api/v1/machines') {
        res.end(JSON.stringify({
          machines: [
            { id: 'm1', name: 'Studio', online: true, trust: 'trusted' },
            { id: 'm2', name: 'Laptop', online: false, trust: 'trusted' }
          ]
        }));
      } else if (req.url === '/api/v1/sessions') {
        res.end(JSON.stringify({
          sessions: [
            { id: 'main-1', machine_id: 'm1', assistant: true, state: holdWorking ? 'working' : 'idle', status: holdWorking ? 'working' : 'idle' },
            { id: 's-ro', machine_id: 'm1', title: 'ReadOnly', assistant: false, read_only: true, state: 'idle', status: 'idle', updated_at: '2026-11-27T09:00:00Z' },
            { id: 's1', machine_id: 'm1', title: 'RepoWorker', assistant: false, state: 'working', status: 'working', updated_at: '2026-11-27T08:00:00Z' }
          ]
        }));
      } else if (req.url === '/api/v1/interactions') {
        res.end(JSON.stringify({
          interactions: [
            { id: 'dec-1', kind: 'permission', status: 'open', summary: 'Run deploy script' }
          ]
        }));
      } else if ((req.url === '/api/v1/todos' || req.url === '/api/v1/tasks') && req.method === 'POST') {
        const parsed = JSON.parse(body);
        // The Core twin answers {"task": …}; the legacy route answers {"todo": …}.
        const record = { id: 'todo-9', title: parsed.title };
        res.end(JSON.stringify(req.url === '/api/v1/tasks' ? { task: record } : { todo: record }));
      } else if (req.url === '/api/v1/assistant/health/intake?space=health' && req.method === 'GET') {
        res.end(JSON.stringify({
          items: waterEnabled ? ['water', 'protein'] : ['protein'],
          water: { today: waterToday, goal: 2000 }
        }));
      } else if (req.url === '/api/v1/assistant/health/intake?space=health' && req.method === 'POST') {
        const parsed = JSON.parse(body);
        const amt = Number(parsed.amount || 250);
        waterToday += amt;
        res.end(JSON.stringify({
          entry: { id: parsed.id, kind: 'water', amount: amt },
          today: { water: waterToday, protein: 0 },
          zone: 'Asia/Shanghai'
        }));
      } else if (req.url.startsWith('/api/v1/kb-search')) {
        res.end(JSON.stringify({ hits: [{ path: 'docs/xiaoyi.md', line: 'OpenClaw setup' }] }));
      } else if (req.url === '/api/v1/assistant') {
        res.end(JSON.stringify({ main: 'main-1', main_machine_id: 'm1', conversations: [] }));
      } else if (req.url.includes('/interrupt') && req.method === 'POST') {
        holdWorking = false;
        res.end(JSON.stringify({ ok: true }));
      } else if (req.url.includes('/main-1/messages') && req.method === 'POST') {
        messageSent = true;
        res.end(JSON.stringify({ ok: true }));
      } else if (req.url.includes('/messages') && req.method === 'POST') {
        res.end(JSON.stringify({ ok: true }));
      } else if (req.url.includes('/items')) {
        res.end(JSON.stringify({
          items: messageSent
            ? [{ seq: 2, kind: 'text', role: 'assistant', text: 'Here is your Persona reply.' }]
            : [{ seq: 1, kind: 'text', role: 'assistant', text: 'Previous turn' }]
        }));
      } else {
        res.statusCode = 404;
        res.end(JSON.stringify({ error: 'not found' }));
      }
    });
  });

  return {
    server,
    requests,
    setHoldWorking(v) { holdWorking = v; },
    resetMessageSent() { messageSent = false; },
    async listen() {
      test.after(() => this.close());
      await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
      return `http://127.0.0.1:${server.address().port}`;
    },
    async close() {
      await new Promise((resolve) => server.close(resolve));
    }
  };
}

test('signOpenClawHeaders produces exact 4 Huawei OpenClaw headers by default and supports legacy hag mode', () => {
  const huawei = signOpenClawHeaders({
    ak: 'test-ak',
    sk: 'test-sk-secret',
    agentId: 'agent-123',
    timestampMs: 1764100000000
  });
  const expectedHuaweiSign = createHmac('sha256', 'test-sk-secret')
    .update('1764100000000', 'utf8')
    .digest('base64');
  assert.deepEqual(huawei, {
    'x-access-key': 'test-ak',
    'x-ts': '1764100000000',
    'x-sign': expectedHuaweiSign,
    'x-agent-id': 'agent-123'
  });

  const hag = signOpenClawHeaders({
    ak: 'test-ak',
    sk: 'test-sk-secret',
    agentId: 'agent-123',
    authMode: 'hag',
    timestampMs: 1764100000000,
    nonce: 'deadbeef0102'
  });
  const expectedHagSign = createHmac('sha256', 'test-sk-secret')
    .update('test-ak\nagent-123\n1764100000000\ndeadbeef0102', 'utf8')
    .digest('base64');
  assert.equal(hag['x-hag-ak'], 'test-ak');
  assert.equal(hag['x-hag-signature'], expectedHagSign);
});

test('isWssIpLiteralUrl, computeReconnectDelayMs, parseCliArgs, isHubRecordingAllowed, and loadBridgeConfig validate cleanly', () => {
  assert.equal(isWssIpLiteralUrl('wss://116.63.174.231/openclaw/v1/ws/link'), true);
  assert.equal(isWssIpLiteralUrl('wss://[::1]/openclaw/v1/ws/link'), true);
  assert.equal(isWssIpLiteralUrl('wss://hag.cloud.huawei.com/openclaw/v1/ws/link'), false);
  assert.equal(isWssIpLiteralUrl('ws://127.0.0.1:8080/ws'), false);
  assert.equal(isWssIpLiteralUrl('not-a-url'), false);

  assert.equal(computeReconnectDelayMs(0), 1000);
  assert.equal(computeReconnectDelayMs(2), 4000);
  assert.equal(computeReconnectDelayMs(10), 30000);

  assert.deepEqual(parseCliArgs(['--check', '--check-ws', '--config', '/tmp/cfg.json']), {
    check: true,
    checkWs: true,
    help: false,
    configFile: '/tmp/cfg.json'
  });
  assert.equal(isHubRecordingAllowed(['modules', 'module.recording']), true);
  assert.equal(isHubRecordingAllowed(['modules', 'module.voice']), false);
  assert.equal(isHubRecordingAllowed(['file_upload']), false);
  assert.equal(isHubRecordingAllowed([]), false);

  assert.throws(() => loadBridgeConfig({}), /Missing required configuration/);
  const defaultCfg = loadBridgeConfig({
    XIAOYI_AK: 'ak',
    XIAOYI_SK: 'sk',
    XIAOYI_AGENT_ID: 'agent-1',
    PERSONA_HUB_URL: 'https://hub.example.com/',
    PERSONA_HUB_TOKEN: 'tok-1'
  });
  assert.equal(defaultCfg.wsUrl, DEFAULT_OPENCLAW_WS_URL);
  assert.equal(defaultCfg.wsUrl2, DEFAULT_OPENCLAW_WS_URL_2);
  assert.equal(defaultCfg.heartbeatMs, DEFAULT_HEARTBEAT_MS);
  assert.equal(defaultCfg.authMode, 'huawei');
  assert.equal(defaultCfg.hubUrl, 'https://hub.example.com');

  const disabledWs2Cfg = loadBridgeConfig({
    XIAOYI_AK: 'ak',
    XIAOYI_SK: 'sk',
    XIAOYI_AGENT_ID: 'agent-1',
    XIAOYI_WS_URL_2: 'none',
    PERSONA_HUB_URL: 'https://hub.example.com',
    PERSONA_HUB_TOKEN: 'tok-1'
  });
  assert.equal(disabledWs2Cfg.wsUrl2, '');

  const customWs1Cfg = loadBridgeConfig({
    XIAOYI_AK: 'ak',
    XIAOYI_SK: 'sk',
    XIAOYI_AGENT_ID: 'agent-1',
    XIAOYI_WS_URL: 'ws://127.0.0.1:9999/ws',
    PERSONA_HUB_URL: 'https://hub.example.com',
    PERSONA_HUB_TOKEN: 'tok-1'
  });
  assert.equal(customWs1Cfg.wsUrl2, '');

  assert.throws(() => loadBridgeConfig({
    XIAOYI_AK: 'ak',
    XIAOYI_SK: 'sk',
    XIAOYI_AGENT_ID: 'agent-1',
    XIAOYI_WS_URL: 'http://bad',
    PERSONA_HUB_URL: 'https://hub.example.com',
    PERSONA_HUB_TOKEN: 'tok-1'
  }), /ws:\/\/ or wss:\/\//);

  const ignored = unwrapOpenClawEnvelope({ msgType: 'heartbeat', timestamp: 1 });
  assert.equal(ignored.ignore, true);
});

test('Rfc6455WebSocket connects without permessage-deflate, handles Ping/Pong, and reassembles fragmented frames', async () => {
  const wsServer = createMockWsServer();
  const wsUrl = await wsServer.listen();
  try {
    const ws = new Rfc6455WebSocket(wsUrl, { headers: { 'x-access-key': 'ak-test' } });
    let opened = false;
    let pongPayload = '';
    const messages = [];

    await new Promise((resolve, reject) => {
      ws.addEventListener('open', () => {
        opened = true;
        resolve();
      });
      ws.addEventListener('error', reject);
    });
    assert.equal(opened, true);
    const conn = await wsServer.waitForConnections(1);
    assert.equal(conn.headers['sec-websocket-extensions'], undefined);
    assert.equal(conn.headers['x-access-key'], 'ak-test');

    ws.addEventListener('pong', (ev) => { pongPayload = ev.data.toString('utf8'); });
    ws.addEventListener('message', (ev) => { messages.push(ev.data); });

    ws.ping('hb-1');
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(conn.pings[0], 'hb-1');
    assert.equal(pongPayload, 'hb-1');

    conn.sendFragmentedText(['{"hello":', '"world"}']);
    await new Promise((r) => setTimeout(r, 80));
    assert.deepEqual(messages, ['{"hello":"world"}']);

    ws.close(1000, 'done');
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(ws.readyState, 3);
  } finally {
    await wsServer.close();
  }
});

test('handleOpenClawRpc handles bare JSON-RPC status, todos, water, agent task, kb search, streaming ask, approval refusal, and recording module off', async () => {
  const hub = createMockHubServer({ recordingEnabled: false });
  const hubUrl = await hub.listen();
  const hubClient = new PersonaHubClient({ hubUrl, hubToken: 'synthetic-token', manager: 'work', askTimeoutMs: 4000 });

  try {
    const pingOut = [];
    await handleOpenClawRpc({ jsonrpc: '2.0', id: 'p1', method: 'ping' }, hubClient, (f) => pingOut.push(f));
    assert.equal(pingOut[0].result.pong, true);

    const approvalOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'a1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: 'Approve pending' }] } }
    }, hubClient, (f) => approvalOut.push(f));
    assert.equal(approvalOut[0].result.status.state, 'input-required');
    assert.ok(approvalOut[0].result.status.message.parts[0].text.includes('unlocked phone'));
    assert.ok(!hub.requests.some((r) => r.url.includes('/resolve')));

    const recOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'r1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: 'Start meeting recording' }] } }
    }, hubClient, (f) => recOut.push(f));
    assert.equal(recOut[0].result.status.state, 'rejected');
    assert.equal(recOut[0].result.status.message.parts[0].text, 'Meeting recording is off on this hub.');

    const statusOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 's1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: 'Check status' }] } }
    }, hubClient, (f) => statusOut.push(f));
    assert.ok(statusOut[0].result.status.message.parts[0].text.includes('1 working, 1 need you'));

    const todoOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 't1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: '新建待办：验证小艺通道' }] } }
    }, hubClient, (f) => todoOut.push(f));
    assert.ok(todoOut[0].result.status.message.parts[0].text.includes('验证小艺通道'));

    const waterOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'w1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: 'Log water 350 ml' }] } }
    }, hubClient, (f) => waterOut.push(f));
    assert.equal(waterOut[0].result.status.message.parts[0].text, 'Logged 350 ml. Today: 850 / 2000 ml.');
    for (const req of hub.requests.filter((r) => r.url !== '/api/v1/health')) {
      assert.equal(req.protocol, '3');
      assert.equal(req.minHub, '1');
    }
    const waterPost = hub.requests.find((r) => r.url.includes('/health/intake') && r.method === 'POST');
    assert.equal(waterPost.manager, '');

    const agentOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'ag1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: 'Send to agent: on Studio: run all tests' }] } }
    }, hubClient, (f) => agentOut.push(f));
    assert.equal(agentOut[0].result.status.message.parts[0].text, 'Sent to RepoWorker (Studio).');
    assert.ok(hub.requests.some((r) => r.url === '/api/v1/sessions/m1/s1/messages' && r.method === 'POST'));
    assert.ok(!hub.requests.some((r) => r.url.includes('/s-ro/')));

    const kbOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'k1',
      method: 'SendMessage',
      params: { message: { parts: [{ text: 'Search knowledge: OpenClaw' }] } }
    }, hubClient, (f) => kbOut.push(f));
    assert.ok(kbOut[0].result.status.message.parts[0].text.includes('docs/xiaoyi.md'));

    const streamOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'm1',
      method: 'SendStreamingMessage',
      params: { taskId: 'task-stream-1', message: { parts: [{ text: 'Summarize my day' }] } }
    }, hubClient, (f) => streamOut.push(f));
    assert.ok(streamOut.some((f) => f.method === 'TaskStatusUpdate' && f.params.status.state === 'working'));
    assert.ok(streamOut.some((f) => f.method === 'TaskArtifactUpdate'));
    const finalFrame = streamOut.find((f) => f.id === 'm1');
    assert.equal(finalFrame.result.status.state, 'completed');
    assert.equal(finalFrame.result.status.message.parts[0].text, 'Here is your Persona reply.');
  } finally {
    await hub.close();
  }

  const noWaterHub = createMockHubServer({ waterEnabled: false });
  const noWaterUrl = await noWaterHub.listen();
  try {
    const noWaterClient = new PersonaHubClient({ hubUrl: noWaterUrl, hubToken: 'tok', askTimeoutMs: 2000 });
    const errOut = [];
    await handleOpenClawRpc({
      jsonrpc: '2.0',
      id: 'w-off',
      method: 'SendMessage',
      params: { message: { parts: [{ text: '喝水' }] } }
    }, noWaterClient, (f) => errOut.push(f));
    assert.ok(errOut[0].error.message.includes('Water tracking'));
  } finally {
    await noWaterHub.close();
  }
});

test('OpenClawBridge completes dual-server WebSocket round-trip via Rfc6455WebSocket (auth headers, routing, streaming, clearContext, cancel, heartbeat+ping, reconnect)', async () => {
  const hub = createMockHubServer({ recordingEnabled: false });
  const wsServer1 = createMockWsServer();
  const wsServer2 = createMockWsServer();
  const hubUrl = await hub.listen();
  const wsUrl = await wsServer1.listen();
  const wsUrl2 = await wsServer2.listen();

  const cfg = {
    wsUrl,
    wsUrl2,
    authMode: 'huawei',
    ak: 'demo-ak-value',
    sk: 'demo-sk-secret-never-logged',
    agentId: 'agent-e2e-1',
    hubUrl,
    hubToken: 'demo-hub-token-never-logged',
    manager: '',
    heartbeatMs: 1100,
    askTimeoutMs: 4000
  };

  const silentLogger = { info() {}, warn() {}, error() {} };
  const bridge = new OpenClawBridge(cfg, { logger: silentLogger });
  test.after(() => bridge.stop());
  bridge.start();

  try {
    // 1. Both servers connect with clean URLs, exact 4 headers, no permessage-deflate, and send clawd_bot_init
    const [conn1, conn2Server2] = await Promise.all([
      wsServer1.waitForConnections(1),
      wsServer2.waitForConnections(1)
    ]);
    assert.equal(conn1.url, '/openclaw/v1/ws/link');
    assert.equal(conn1.headers['sec-websocket-extensions'], undefined);
    assert.equal(conn1.headers['x-access-key'], 'demo-ak-value');
    assert.equal(conn1.headers['x-agent-id'], 'agent-e2e-1');
    const expectedSign = createHmac('sha256', cfg.sk).update(conn1.headers['x-ts'], 'utf8').digest('base64');
    assert.equal(conn1.headers['x-sign'], expectedSign);
    assert.equal(conn1.headers['x-hag-trace-id'], undefined);

    const [init1, init2] = await Promise.all([
      conn1.waitForMessage((m) => m.msgType === 'clawd_bot_init'),
      conn2Server2.waitForMessage((m) => m.msgType === 'clawd_bot_init')
    ]);
    assert.equal(init1.agentId, 'agent-e2e-1');
    assert.equal(init2.agentId, 'agent-e2e-1');

    // 2. Streaming request on server1 emits reasoningText chunks + final text artifact-update cleanly
    conn1.sendJson({
      agentId: 'agent-e2e-1',
      jsonrpc: '2.0',
      id: 'rpc-1',
      method: 'message/stream',
      sessionId: 'sess-hw-1',
      params: { id: 'task-hw-1', sessionId: 'sess-hw-1', message: { role: 'user', parts: [{ kind: 'text', text: 'Summarize my notes' }] } }
    });

    const finalStreamEnvelope = await conn1.waitForMessage((m) => {
      if (m.msgType !== 'agent_response' || m.taskId !== 'task-hw-1') return false;
      const detail = JSON.parse(m.msgDetail);
      return detail.result?.kind === 'artifact-update' && detail.result?.final === true;
    });
    assert.equal(finalStreamEnvelope.sessionId, 'sess-hw-1');
    assert.equal(conn2Server2.received.some((m) => m.sessionId === 'sess-hw-1'), false);

    const finalDetail = JSON.parse(finalStreamEnvelope.msgDetail);
    assert.equal(finalDetail.result.contextId, undefined);
    assert.equal(finalDetail.result.artifact.parts[0].kind, 'text');
    assert.equal(finalDetail.result.artifact.parts[0].mediaType, undefined);
    assert.equal(finalDetail.result.artifact.parts[0].text, 'Here is your Persona reply.');
    assert.ok(conn1.received.some((m) => {
      if (m.msgType !== 'agent_response' || m.taskId !== 'task-hw-1') return false;
      const detail = JSON.parse(m.msgDetail);
      return detail.result?.kind === 'artifact-update' && detail.result?.final === false && detail.result?.artifact?.parts?.[0]?.kind === 'reasoningText';
    }));

    // 2b. Session on server2 routes replies strictly back to server2
    conn2Server2.sendJson({
      agentId: 'agent-e2e-1',
      jsonrpc: '2.0',
      id: 'rpc-live-2',
      method: 'message/stream',
      sessionId: 'sess-live-2',
      params: {
        id: 'task-live-2',
        sessionId: 'sess-live-2',
        message: { role: 'user', parts: [{ kind: 'text', text: 'Check status' }] }
      }
    });
    const server2Final = await conn2Server2.waitForMessage((m) => {
      if (m.msgType !== 'agent_response' || m.taskId !== 'task-live-2') return false;
      const detail = JSON.parse(m.msgDetail);
      return detail.result?.kind === 'artifact-update' && detail.result?.final === true;
    });
    assert.equal(server2Final.sessionId, 'sess-live-2');
    assert.ok(JSON.parse(server2Final.msgDetail).result.artifact.parts[0].text.includes('1 working, 1 need you'));
    assert.equal(conn1.received.some((m) => m.sessionId === 'sess-live-2'), false);

    // 3. `clearContext` clears cached session mapping and omits spurious error property
    assert.ok(bridge.sessionContexts.has('sess-hw-1'));
    conn1.sendJson({
      agentId: 'agent-e2e-1',
      jsonrpc: '2.0',
      id: 'rpc-clear',
      method: 'clearContext',
      sessionId: 'sess-hw-1',
      params: {}
    });
    const clearedEnv = await conn1.waitForMessage((m) => m.msgType === 'agent_response' && JSON.parse(m.msgDetail).id === 'rpc-clear');
    const clearedDetail = JSON.parse(clearedEnv.msgDetail);
    assert.equal(clearedDetail.result.status.state, 'cleared');
    assert.equal(clearedDetail.error, undefined);
    assert.equal(bridge.sessionContexts.has('sess-hw-1'), false);

    // 4. `tasks/cancel` interrupts active turn on Hub and returns clean canceled status
    hub.resetMessageSent();
    hub.setHoldWorking(true);
    conn1.sendJson({
      agentId: 'agent-e2e-1',
      jsonrpc: '2.0',
      id: 'rpc-run',
      method: 'message/stream',
      sessionId: 'sess-hw-2',
      params: { id: 'task-cancel-1', sessionId: 'sess-hw-2', message: { role: 'user', parts: [{ kind: 'text', text: 'Long running task' }] } }
    });
    await conn1.waitForMessage((m) => m.msgType === 'agent_response' && m.taskId === 'task-cancel-1');
    await new Promise((r) => setTimeout(r, 40));
    conn1.sendJson({
      agentId: 'agent-e2e-1',
      jsonrpc: '2.0',
      id: 'rpc-cancel',
      method: 'tasks/cancel',
      sessionId: 'sess-hw-2',
      taskId: 'task-cancel-1',
      params: { id: 'task-cancel-1' }
    });
    const cancelEnv = await conn1.waitForMessage((m) => m.msgType === 'agent_response' && JSON.parse(m.msgDetail).id === 'rpc-cancel');
    const cancelDetail = JSON.parse(cancelEnv.msgDetail);
    assert.equal(cancelDetail.result.status.state, 'canceled');
    assert.equal(cancelDetail.error, undefined);
    assert.ok(hub.requests.some((r) => r.url.includes('/interrupt')));

    // 5. Periodic app heartbeat + RFC 6455 Ping
    const hb = await conn1.waitForMessage((m) => m.msgType === 'heartbeat', 2500);
    assert.equal(hb.agentId, 'agent-e2e-1');
    assert.ok(conn1.pings.length >= 1);

    // 6. Automatic reconnect on server1 when socket closes
    conn1.closeSocket(1000);
    const conn1Reconnected = await wsServer1.waitForConnections(2, 3000);
    const initReconnected = await conn1Reconnected.waitForMessage((m) => m.msgType === 'clawd_bot_init');
    assert.equal(initReconnected.agentId, 'agent-e2e-1');
  } finally {
    bridge.stop();
    await wsServer1.close();
    await wsServer2.close();
    await hub.close();
  }
});

test('runPreflightCheck validates Hub + live WS stay-open handshake, catches post-init closes, and never leaks secrets', async () => {
  const hub = createMockHubServer({ recordingEnabled: false });
  const goodWsServer = createMockWsServer();
  const badWsServer = createMockWsServer({ dropAfterInit: true });
  const hubUrl = await hub.listen();
  const goodWsUrl = await goodWsServer.listen();
  const badWsUrl = await badWsServer.listen();

  const cfg = {
    wsUrl: goodWsUrl,
    wsUrl2: '',
    authMode: 'huawei',
    ak: 'ak-preflight',
    sk: 'super-secret-sk-must-not-print',
    agentId: 'agent-preflight',
    hubUrl,
    hubToken: 'super-secret-hub-token-must-not-print',
    manager: ''
  };

  try {
    const okReport = await runPreflightCheck(cfg, { checkWs: true, wsStayOpenMs: 120 });
    assert.equal(okReport.ok, true);
    assert.equal(okReport.checks.hubHealth.ok, true);
    assert.equal(okReport.checks.hubAuth.ok, true);
    assert.equal(okReport.checks.recordingModule.allowed, false);
    assert.equal(okReport.checks.wsHandshake.ok, true);

    const formatted = formatPreflightReport(okReport);
    assert.ok(formatted.includes('PASS'));
    assert.ok(!formatted.includes(cfg.sk), 'preflight report must never contain SK');
    assert.ok(!formatted.includes(cfg.hubToken), 'preflight report must never contain hub token');

    const droppedReport = await runPreflightCheck({ ...cfg, wsUrl: badWsUrl }, { checkWs: true, wsStayOpenMs: 250 });
    assert.equal(droppedReport.ok, false);
    assert.equal(droppedReport.checks.wsHandshake.ok, false);
    assert.ok(droppedReport.checks.wsHandshake.detail.includes('closed after clawd_bot_init'));

    const dualTolerantReport = await runPreflightCheck(
      { ...cfg, wsUrl: badWsUrl, wsUrl2: goodWsUrl },
      { checkWs: true, wsStayOpenMs: 250 }
    );
    assert.equal(dualTolerantReport.ok, true);
    assert.equal(dualTolerantReport.checks.wsHandshake.ok, true);
    assert.ok(dualTolerantReport.checks.wsHandshake.detail.includes('server1 [FAIL]'));
    assert.ok(dualTolerantReport.checks.wsHandshake.detail.includes('server2 [PASS]'));
  } finally {
    await goodWsServer.close();
    await badWsServer.close();
    await hub.close();
  }

  // Verify OpenClawBridge stability threshold preserves attempt backoff when dropping early, and resets after stableConnectionMs
  const flakyServer = createMockWsServer();
  const flakyUrl = await flakyServer.listen();
  const silentLogger = { info() {}, warn() {}, error() {} };
  const flakyBridge = new OpenClawBridge({
    ...cfg,
    wsUrl: flakyUrl,
    wsUrl2: '',
    heartbeatMs: 5000,
    askTimeoutMs: 2000
  }, { logger: silentLogger, stableConnectionMs: 120 });
  test.after(() => flakyBridge.stop());
  flakyBridge.start();
  try {
    const firstConn = await flakyServer.waitForConnections(1);
    await firstConn.waitForMessage((m) => m.msgType === 'clawd_bot_init');
    firstConn.closeSocket(1000);
    await new Promise((r) => setTimeout(r, 40));
    assert.equal(flakyBridge.servers.get('server1').attempt, 1);

    const secondConn = await flakyServer.waitForConnections(2, 2500);
    await secondConn.waitForMessage((m) => m.msgType === 'clawd_bot_init');
    await new Promise((r) => setTimeout(r, 170));
    assert.equal(flakyBridge.servers.get('server1').attempt, 0);
  } finally {
    flakyBridge.stop();
    await flakyServer.close();
  }

  const badAuthHub = createMockHubServer({ rejectAuth: true });
  const badUrl = await badAuthHub.listen();
  try {
    const failReport = await runPreflightCheck({ ...cfg, hubUrl: badUrl }, { checkWs: false });
    assert.equal(failReport.ok, false);
    assert.equal(failReport.checks.hubAuth.ok, false);
    assert.ok(failReport.checks.hubAuth.detail.includes('401'));
  } finally {
    await badAuthHub.close();
  }
});

test('PersonaHubClient.sendAgentTask skips archived/non-sendable sessions and falls back across online machines when machineName is omitted', async () => {
  const posted = [];
  const fetchImpl = async (url, init = {}) => {
    const path = new URL(url).pathname;
    if (path === '/api/v1/machines') {
      return Response.json({
        machines: [
          { id: 'm-idle', name: 'IdleLaptop', online: true, trust: 'trusted' },
          { id: 'm-work', name: 'DevBox', online: true, trust: 'trusted' }
        ]
      });
    }
    if (path === '/api/v1/sessions') {
      return Response.json({
        sessions: [
          {
            id: 's-archived',
            machine_id: 'm-idle',
            title: 'OldArchived',
            status: 'idle',
            archived: true,
            updated_at: '2026-12-21T12:00:00Z'
          },
          {
            id: 's-nosend',
            machine_id: 'm-idle',
            title: 'NoSendFlag',
            status: 'idle',
            capabilities: { send: false },
            updated_at: '2026-12-21T11:55:00Z'
          },
          {
            id: 's-ro-reason',
            machine_id: 'm-work',
            title: 'LockedSession',
            status: 'idle',
            read_only_reason: 'another_owner',
            updated_at: '2026-12-21T11:50:00Z'
          },
          {
            id: 's-live',
            machine_id: 'm-work',
            title: 'ActiveCoder',
            status: 'idle',
            updated_at: '2026-12-21T11:00:00Z'
          }
        ]
      });
    }
    if (init.method === 'POST' && path.endsWith('/messages')) {
      posted.push({ path, body: JSON.parse(init.body) });
      return Response.json({ ok: true });
    }
    return new Response('not found', { status: 404 });
  };

  const client = new PersonaHubClient(
    { hubUrl: 'https://hub.example.test', hubToken: 'tok' },
    fetchImpl
  );

  // Without explicit machineName: skips non-sendable/archived sessions on m-idle and m-work and picks DevBox/s-live.
  const receipt = await client.sendAgentTask('run unit tests');
  assert.equal(receipt, 'Sent to ActiveCoder (DevBox).');
  assert.equal(posted.length, 1);
  assert.equal(posted[0].path, '/api/v1/sessions/m-work/s-live/messages');
  assert.equal(posted[0].body.text, 'run unit tests');

  // With explicit machineName targeting the idle machine: must NOT silently switch to DevBox.
  await assert.rejects(
    () => client.sendAgentTask('run unit tests', 'IdleLaptop'),
    /No active session found on IdleLaptop/
  );
});

test('isRecordingAllowed, start_recording, and runPreflightCheck fail closed when hub health check fails', async () => {
  const failingFetchImpls = [
    async () => {
      throw new Error('ECONNREFUSED');
    },
    async () => new Response('service unavailable', { status: 503 }),
    async () => new Response('not-json', { status: 200, headers: { 'content-type': 'text/plain' } })
  ];

  for (const fetchImpl of failingFetchImpls) {
    const client = new PersonaHubClient(
      { hubUrl: 'https://hub.example.test', hubToken: 'tok' },
      fetchImpl
    );
    assert.equal(await client.isRecordingAllowed(), false);

    const out = [];
    await handleOpenClawRpc(
      {
        jsonrpc: '2.0',
        id: 'rec-fail-closed',
        method: 'SendMessage',
        params: { message: { parts: [{ text: 'Start meeting recording' }] } }
      },
      client,
      (frame) => out.push(frame)
    );
    assert.equal(out.length, 1);
    assert.equal(out[0].result.status.state, 'rejected');
    assert.equal(out[0].result.status.message.parts[0].text, RECORDING_OFF_MESSAGE);
  }

  const report = await runPreflightCheck(
    {
      wsUrl: 'ws://127.0.0.1:9999/ws',
      wsUrl2: '',
      authMode: 'huawei',
      ak: 'ak-preflight',
      sk: 'sk-preflight',
      agentId: 'agent-preflight',
      hubUrl: 'https://hub.example.test',
      hubToken: 'tok-preflight',
      manager: ''
    },
    {
      checkWs: false,
      fetchImpl: async (url) => {
        const path = new URL(url).pathname;
        if (path === '/api/v1/health') {
          throw new Error('hub health unreachable');
        }
        if (path === '/api/v1/machines') {
          return Response.json({ machines: [] });
        }
        if (path === '/api/v1/assistant') {
          return Response.json({ main: 'main-1' });
        }
        return new Response('not found', { status: 404 });
      }
    }
  );
  assert.equal(report.ok, false);
  assert.equal(report.checks.hubHealth.ok, false);
  assert.deepEqual(report.checks.recordingModule, {
    ok: true,
    allowed: false,
    detail: 'off (hub health unreachable; recording requests will fail closed)'
  });
});

test('Rfc6455WebSocket destroys late upgrades after close() and enforces payload limits and RFC 6455 frame validation', async () => {
  const sendRawFrame = (socket, firstByte, payload, { secondByteOverride = null, len64 = null } = {}) => {
    const buf = Buffer.isBuffer(payload) ? payload : Buffer.from(payload || '');
    let header;
    if (len64 !== null) {
      header = Buffer.alloc(10);
      header[0] = firstByte;
      header[1] = secondByteOverride !== null ? secondByteOverride : 127;
      header.writeBigUInt64BE(len64, 2);
    } else if (buf.length < 126) {
      header = Buffer.from([firstByte, secondByteOverride !== null ? secondByteOverride : buf.length]);
    } else {
      header = Buffer.alloc(4);
      header[0] = firstByte;
      header[1] = secondByteOverride !== null ? secondByteOverride : 126;
      header.writeUInt16BE(buf.length, 2);
    }
    socket.write(Buffer.concat([header, buf]));
  };

  // 1. Late 101 upgrade after close() while CONNECTING must NOT resurrect socket or emit open.
  let upgradedServerSocket = null;
  let releaseUpgrade = null;
  let serverSocketClosed = false;
  const delayedUpgradeServer = http.createServer((_req, res) => {
    res.statusCode = 426;
    res.end();
  });
  delayedUpgradeServer.on('upgrade', (req, socket) => {
    upgradedServerSocket = socket;
    socket.on('error', () => {});
    socket.on('end', () => socket.destroy());
    socket.on('close', () => { serverSocketClosed = true; });
    socket.resume();
    const key = req.headers['sec-websocket-key'];
    const accept = createHash('sha1').update(`${key}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest('base64');
    releaseUpgrade = () => {
      if (!socket.destroyed && socket.writable) {
        socket.write(
          'HTTP/1.1 101 Switching Protocols\r\n' +
          'Upgrade: websocket\r\n' +
          'Connection: Upgrade\r\n' +
          `Sec-WebSocket-Accept: ${accept}\r\n\r\n`
        );
      }
    };
  });
  await new Promise((resolve) => delayedUpgradeServer.listen(0, '127.0.0.1', resolve));
  const delayedUrl = `ws://127.0.0.1:${delayedUpgradeServer.address().port}/ws`;
  try {
    const ws = new Rfc6455WebSocket(delayedUrl);
    let openFired = false;
    let closeCount = 0;
    ws.addEventListener('open', () => { openFired = true; });
    ws.addEventListener('close', () => { closeCount++; });
    // Wait until the server has received the upgrade request, then close before 101 is sent.
    const waitStart = Date.now();
    while (!releaseUpgrade && Date.now() - waitStart < 1500) {
      await new Promise((r) => setTimeout(r, 10));
    }
    assert.ok(releaseUpgrade, 'server should receive upgrade request');
    ws.close(1000, 'cancel-before-upgrade');
    // Also exercise the in-flight upgrade event race directly on the already-closed request.
    let lateSocketDestroyed = false;
    ws._req.emit(
      'upgrade',
      { headers: { 'sec-websocket-accept': 'ignored' } },
      { destroy() { lateSocketDestroyed = true; } },
      Buffer.alloc(0)
    );
    releaseUpgrade();
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(openFired, false, 'late 101 upgrade must never emit open on a closed socket');
    assert.equal(ws.readyState, 3);
    assert.equal(closeCount, 1);
    assert.equal(lateSocketDestroyed, true, 'late upgraded socket must be destroyed immediately');
    assert.equal(serverSocketClosed || Boolean(upgradedServerSocket?.destroyed), true);
  } finally {
    try { upgradedServerSocket?.destroy(); } catch (_) {}
    await new Promise((resolve) => delayedUpgradeServer.close(resolve));
  }

  // 2. Oversized single frame, oversized fragmented message, and malformed control/fragment frames fail closed.
  const runFrameCase = async (sendMalicious, expectedCode) => {
    let activeSocket = null;
    const rawServer = http.createServer((_req, res) => { res.statusCode = 426; res.end(); });
    rawServer.on('upgrade', (req, socket) => {
      activeSocket = socket;
      socket.on('error', () => {});
      socket.on('end', () => socket.destroy());
      socket.resume();
      const key = req.headers['sec-websocket-key'];
      const accept = createHash('sha1').update(`${key}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest('base64');
      socket.write(
        'HTTP/1.1 101 Switching Protocols\r\n' +
        'Upgrade: websocket\r\n' +
        'Connection: Upgrade\r\n' +
        `Sec-WebSocket-Accept: ${accept}\r\n\r\n`
      );
      sendMalicious(socket);
    });
    await new Promise((resolve) => rawServer.listen(0, '127.0.0.1', resolve));
    const url = `ws://127.0.0.1:${rawServer.address().port}/ws`;
    try {
      const ws = new Rfc6455WebSocket(url, { maxPayloadBytes: 64, maxFragments: 4 });
      const messages = [];
      const errors = [];
      const closed = await new Promise((resolve) => {
        ws.addEventListener('message', (ev) => messages.push(ev.data));
        ws.addEventListener('error', (err) => errors.push(err));
        ws.addEventListener('close', (ev) => resolve(ev));
      });
      assert.equal(messages.length, 0);
      assert.ok(errors.length >= 1, 'protocol or size violation should emit error');
      assert.equal(closed.code, expectedCode);
      assert.equal(ws.readyState, 3);
    } finally {
      try { activeSocket?.destroy(); } catch (_) {}
      await new Promise((resolve) => rawServer.close(resolve));
    }
  };

  // Oversized single text frame (128 > 64) -> 1009
  await runFrameCase((socket) => sendRawFrame(socket, 0x81, Buffer.alloc(128, 0x61)), 1009);
  // Oversized fragmented message (40 + 40 = 80 > 64) -> 1009
  await runFrameCase((socket) => {
    sendRawFrame(socket, 0x01, Buffer.alloc(40, 0x61));
    sendRawFrame(socket, 0x80, Buffer.alloc(40, 0x62));
  }, 1009);
  // 64-bit length with MSB set (>= 2^63) -> 1002
  await runFrameCase((socket) => sendRawFrame(socket, 0x81, Buffer.alloc(0), { len64: 1n << 63n }), 1002);
  // Fragmented Ping control frame (fin=0) -> 1002
  await runFrameCase((socket) => sendRawFrame(socket, 0x09, Buffer.from('hi')), 1002);
  // Control frame payload > 125 bytes -> 1002
  await runFrameCase((socket) => sendRawFrame(socket, 0x89, Buffer.alloc(126, 0x70)), 1002);
  // Unexpected continuation frame with no active fragment -> 1002
  await runFrameCase((socket) => sendRawFrame(socket, 0x80, Buffer.from('orphan')), 1002);
  // Interleaved new data frame during active fragmentation -> 1002
  await runFrameCase((socket) => {
    sendRawFrame(socket, 0x01, Buffer.from('part1'));
    sendRawFrame(socket, 0x81, Buffer.from('interleaved'));
  }, 1002);
  // Non-zero RSV1 bit when no extensions negotiated -> 1002
  await runFrameCase((socket) => sendRawFrame(socket, 0xC1, Buffer.from('rsv')), 1002);
  // 1-byte close frame payload -> 1002
  await runFrameCase((socket) => sendRawFrame(socket, 0x88, Buffer.from([0x03])), 1002);
  // Repeated empty continuation frames exceeding maxFragments -> 1009
  await runFrameCase((socket) => {
    sendRawFrame(socket, 0x01, Buffer.alloc(0));
    for (let i = 0; i < 6; i++) sendRawFrame(socket, 0x00, Buffer.alloc(0));
  }, 1009);
});

test('PersonaHubClient.askPersona honors pre-send cancellation, catches final items on idle, and handles non-prefix rewrites', async () => {
  // 1. Pre-send cancellation during resolveMainConversation or baseline read must never publish target or POST /messages.
  let postedCount = 0;
  let cancelFlag = false;
  const targetsPublished = [];
  const preCancelClient = new PersonaHubClient(
    { hubUrl: 'https://hub.example.test', hubToken: 'tok', askTimeoutMs: 2000 },
    async (url, init = {}) => {
      const path = new URL(url).pathname;
      if (path === '/api/v1/assistant') {
        return Response.json({ main: 'main-1', main_machine_id: 'm1', conversations: [] });
      }
      if (path.endsWith('/items')) {
        // Cancel during readBaseline: onTarget must NOT have fired yet.
        cancelFlag = true;
        return Response.json({ items: [] });
      }
      if (init.method === 'POST' && path.endsWith('/messages')) {
        postedCount++;
        return Response.json({ ok: true });
      }
      return Response.json({ items: [] });
    }
  );
  const preCancelRes = await preCancelClient.askPersona('Do not send this', {
    isCancelled: () => cancelFlag,
    onTarget: (target) => targetsPublished.push(target)
  });
  assert.equal(preCancelRes.canceled, true);
  assert.equal(postedCount, 0, 'canceled askPersona must never post /messages to Hub');
  assert.equal(targetsPublished.length, 0, 'onTarget must not publish before POST /messages starts');

  // 2. Final /items catch-up after observing idle captures text written between /items and /sessions.
  let itemsCall = 0;
  const chunks = [];
  const catchupClient = new PersonaHubClient(
    { hubUrl: 'https://hub.example.test', hubToken: 'tok', askTimeoutMs: 2000 },
    async (url, init = {}) => {
      const path = new URL(url).pathname;
      if (path === '/api/v1/assistant') {
        return Response.json({ main: 'main-1', main_machine_id: 'm1', conversations: [] });
      }
      if (init.method === 'POST' && path.endsWith('/messages')) {
        return Response.json({ ok: true });
      }
      if (path.endsWith('/items')) {
        itemsCall++;
        if (itemsCall === 1) return Response.json({ items: [{ seq: 1, kind: 'text', role: 'assistant', text: 'Old' }] });
        if (itemsCall === 2) return Response.json({ items: [{ seq: 2, kind: 'text', role: 'assistant', text: 'Part 1' }] });
        return Response.json({ items: [{ seq: 2, kind: 'text', role: 'assistant', text: 'Part 1\n\nFinal answer.' }] });
      }
      if (path === '/api/v1/sessions') {
        // Session flipped idle right after itemsCall === 2 while final text was written.
        return Response.json({ sessions: [{ id: 'main-1', machine_id: 'm1', assistant: true, state: 'idle' }] });
      }
      return new Response('not found', { status: 404 });
    }
  );
  const catchupRes = await catchupClient.askPersona('Give full answer', {
    onChunk: (delta, lastChunk) => chunks.push({ delta, lastChunk })
  });
  assert.equal(catchupRes.canceled, false);
  assert.equal(catchupRes.text, 'Part 1\n\nFinal answer.');
  assert.ok(chunks.some((c) => c.delta === '\n\nFinal answer.'));
  assert.equal(chunks.at(-1).lastChunk, true);

  // 3. Non-prefix rewrite followed by subsequent growth ('red' -> 'blue' -> 'blue sky')
  // must NOT append ' sky' onto stale streamed 'red', while returning authoritative 'blue sky'.
  let rewriteItemsCall = 0;
  let rewriteSessionsCall = 0;
  const rewriteChunks = [];
  const rewriteClient = new PersonaHubClient(
    { hubUrl: 'https://hub.example.test', hubToken: 'tok', askTimeoutMs: 3000 },
    async (url, init = {}) => {
      const path = new URL(url).pathname;
      if (path === '/api/v1/assistant') {
        return Response.json({ main: 'main-1', main_machine_id: 'm1', conversations: [] });
      }
      if (init.method === 'POST' && path.endsWith('/messages')) {
        return Response.json({ ok: true });
      }
      if (path.endsWith('/items')) {
        rewriteItemsCall++;
        if (rewriteItemsCall === 1) return Response.json({ items: [] });
        if (rewriteItemsCall === 2) {
          return Response.json({ items: [{ seq: 2, kind: 'text', role: 'assistant', text: 'red' }] });
        }
        if (rewriteItemsCall === 3) {
          return Response.json({ items: [{ seq: 2, kind: 'text', role: 'assistant', text: 'blue' }] });
        }
        return Response.json({ items: [{ seq: 2, kind: 'text', role: 'assistant', text: 'blue sky' }] });
      }
      if (path === '/api/v1/sessions') {
        rewriteSessionsCall++;
        const state = rewriteSessionsCall < 3 ? 'working' : 'idle';
        return Response.json({ sessions: [{ id: 'main-1', machine_id: 'm1', assistant: true, state }] });
      }
      return new Response('not found', { status: 404 });
    }
  );
  const rewriteRes = await rewriteClient.askPersona('Rewrite test', {
    onChunk: (delta, lastChunk) => rewriteChunks.push({ delta, lastChunk })
  });
  assert.equal(rewriteRes.text, 'blue sky');
  const streamedCombined = rewriteChunks.map((c) => c.delta).join('');
  assert.equal(streamedCombined, 'red', 'must not append post-rewrite suffix onto stale streamed text');
});

test('handleOpenClawRpc rejects duplicate active taskId and OpenClawBridge bounds and cleans sessionServerMap', async () => {
  // 1. Duplicate in-flight taskId must be rejected with -32602 without clobbering the active task handle.
  let releaseFirst = null;
  let firstStarted = null;
  const startedPromise = new Promise((r) => { firstStarted = r; });
  const interrupts = [];
  const stubHub = {
    async interrupt(machineId, sessionId) {
      interrupts.push({ machineId, sessionId });
    },
    async askPersona(_q, { onTarget, isCancelled }) {
      onTarget?.({ machineId: 'm1', sessionId: 'main-1' });
      firstStarted?.();
      await new Promise((r) => { releaseFirst = r; });
      return { text: 'done', canceled: Boolean(isCancelled?.()), machineId: 'm1', sessionId: 'main-1' };
    }
  };
  const activeTasks = new Map();
  const out = [];
  const firstRun = handleOpenClawRpc(
    {
      jsonrpc: '2.0',
      id: 'req-1',
      method: 'SendMessage',
      params: { taskId: 'dup-task-1', message: { parts: [{ text: 'first run' }] } }
    },
    stubHub,
    (f) => out.push(f),
    activeTasks
  );
  await startedPromise;

  const dupOut = [];
  await handleOpenClawRpc(
    {
      jsonrpc: '2.0',
      id: 'req-2',
      method: 'SendMessage',
      params: { taskId: 'dup-task-1', message: { parts: [{ text: 'duplicate run' }] } }
    },
    stubHub,
    (f) => dupOut.push(f),
    activeTasks
  );
  assert.equal(dupOut.length, 1);
  assert.equal(dupOut[0].error?.code, -32602);
  assert.match(dupOut[0].error?.message || '', /already in progress/i);

  const cancelOut = [];
  await handleOpenClawRpc(
    {
      jsonrpc: '2.0',
      id: 'req-cancel',
      method: 'CancelTask',
      params: { taskId: 'dup-task-1' }
    },
    stubHub,
    (f) => cancelOut.push(f),
    activeTasks
  );
  assert.equal(cancelOut[0].result.status.state, 'canceled');
  assert.equal(interrupts.length, 1);
  releaseFirst?.();
  await firstRun;
  assert.equal(activeTasks.size, 0);

  // 2. OpenClawBridge bounds sessionServerMap, deletes on clearContext, and clears on stop().
  const wsServer = createMockWsServer();
  const wsUrl = await wsServer.listen();
  const silentLogger = { info() {}, warn() {}, error() {} };
  const bridge = new OpenClawBridge(
    {
      wsUrl,
      wsUrl2: '',
      authMode: 'huawei',
      ak: 'ak',
      sk: 'sk',
      agentId: 'agent-map',
      hubUrl: 'https://hub.example.test',
      hubToken: 'tok',
      manager: '',
      heartbeatMs: 30000,
      askTimeoutMs: 2000
    },
    { logger: silentLogger }
  );
  test.after(() => bridge.stop());
  bridge.start();
  try {
    const conn = await wsServer.waitForConnections(1);
    await conn.waitForMessage((m) => m.msgType === 'clawd_bot_init');

    for (let i = 0; i < 80; i++) {
      conn.sendJson({
        agentId: 'agent-map',
        jsonrpc: '2.0',
        id: `ping-${i}`,
        method: 'ping',
        sessionId: `sess-${i}`,
        params: {}
      });
    }
    await conn.waitForMessage((m) => m.msgType === 'agent_response' && JSON.parse(m.msgDetail).id === 'ping-79');
    assert.ok(bridge.sessionServerMap.size <= 64, `sessionServerMap should be bounded (got ${bridge.sessionServerMap.size})`);
    assert.equal(bridge.sessionServerMap.has('sess-79'), true);
    assert.equal(bridge.sessionServerMap.has('sess-0'), false);

    conn.sendJson({
      agentId: 'agent-map',
      jsonrpc: '2.0',
      id: 'clear-79',
      method: 'clearContext',
      sessionId: 'sess-79',
      params: {}
    });
    await conn.waitForMessage((m) => m.msgType === 'agent_response' && JSON.parse(m.msgDetail).id === 'clear-79');
    assert.equal(bridge.sessionServerMap.has('sess-79'), false, 'clearContext must drop sessionServerMap entry');

    bridge.stop();
    assert.equal(bridge.sessionServerMap.size, 0, 'stop() must clear sessionServerMap');
  } finally {
    bridge.stop();
    await wsServer.close();
  }
});
