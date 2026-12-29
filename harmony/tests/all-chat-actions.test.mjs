import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {registerHooks,stripTypeScriptTypes} from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(spec,ctx,next) {
    // These tests have no transport. Keep the typed failure boundary without loading device libraries.
    if (spec === '../platform/HubTransport' && ctx.parentURL?.endsWith('/models/AllChatActions.ets')) {
      return { url: 'data:text/javascript,export class HttpFailure extends Error {}', shortCircuit: true };
    }
    if(spec.startsWith('.') && ctx.parentURL?.includes('/entry/src/main/ets/models/')) return resolveArkTSImport(spec,ctx.parentURL);
    return next(spec,ctx);
  },
  load(url,ctx,next) {
    if(!url.endsWith('.ets'))return next(url,ctx);
    return {format:'module',source:stripTypeScriptTypes(readFileSync(new URL(url),'utf8').replace(/@ObservedV2\s*|@Trace\s+/g,'')),shortCircuit:true};
  }
});
const {AllChatActions,ChatActionTarget}=await import('../entry/src/main/ets/models/AllChatActions.ets');
const {ResourceRow}=await import('../entry/src/main/ets/models/Wire.ets');
function conversation(id,machine='studio',extra={}) {
  const r=ResourceRow.from({session_id:id,machine_id:machine,title:id,...extra},'conversation');r.group='group';r.manager='assistant';return r;
}
const tick=()=>new Promise(done=>setImmediate(done));
async function setup(change,features=['direction_sessions'],extraConfig={}) {
  const rows=['main','background','inbox-item','lead'].map(id=>conversation(id));let gen=1;
  const list=[{id:'lead',name:'Design'},{id:'main',name:'Main',secretary:true}];const calls=[];
  const client={connected:true,demo:false,features,profile:{id:'group',manager:'assistant'},mainId:'main',mainMachineId:'studio',
    sidebarConfig:JSON.stringify({background_supervisor:'background',leaders:['lead'],conversation_pins_supported:true,pinned_conversations:[],...extraConfig}),
    conversations:rows,sessions:[],todos:[],
    scope:()=> 'group/assistant',connectionGeneration:()=>gen,owns:(n,s)=>n===gen&&s==='group/assistant',
    operationBlocked:()=>false,refresh:async()=>{},refreshAssistantSettings:async()=>({}),repo:()=>({call:async(path,method='GET',body={},token,admit,comp,ack,empty,bytes,headers)=>{
      if(method==='GET')return{directions:list};
      if(admit&&!admit())throw new Error('request_updated');
      calls.push({path,method,body,headers});return change?change(path,body,method,headers):{ok:true};
    }})};
  const model=new AllChatActions();model.bind(client);await tick();
  return {model,client,rows,calls,target:(i=2)=>new ChatActionTarget(client,rows[i]),retire:()=>{gen++;model.bind(client)}};
}
test('scope, built-in supervisors and cross-machine duplicates decide chat mutation eligibility',async()=>{
  const {client,model,rows,target}=await setup();
  assert.equal(model.canChangeChat(target(0)),false);assert.equal(model.canChangeChat(target(1)),false);
  assert.equal(model.canChangeChat(target(2)),true);assert.equal(model.canChangeChat(target(3)),true);
  rows[2].group='foreign';assert.equal(model.canChangeChat(target()),false);rows[2].group='group';
  rows[2].manager='other';assert.equal(model.canChangeChat(target()),false);rows[2].manager='assistant';
  client.conversations.push(conversation('inbox-item','other'));assert.equal(model.canChangeChat(target()),false);
  const older=await setup(undefined,[]);assert.equal(older.model.canChangeChat(older.target()),true);
});
test('archiving hides only its scoped row and restores it on rejection; stale confirmations never dispatch',async()=>{
  const gate=Promise.withResolvers();const s=await setup(()=>gate.promise);const t=s.target();
  const attempt=s.model.archive(t);await s.model.archive(t);assert.deepEqual(s.model.hidden,[t.key]);assert.equal(s.calls.length,1);
  gate.reject(Object.assign(new Error('forbidden'),{code:'forbidden',status:403}));await attempt;
  assert.deepEqual(s.model.hidden,[]);assert.equal(s.client.conversations.length,4);assert.equal(s.model.notice,'permission_denied');
  s.retire();await s.model.pinConversation(t);assert.equal(s.calls.length,1);
  const ok=await setup();await ok.model.archive(ok.target());assert.equal(ok.client.conversations.length,3);
  assert.equal(ok.calls[0].path,'/api/v1/assistant/conversations/inbox-item/archive');
});
test('unified pin and unpin actions use the pin endpoint immediately and update sidebarConfig',async()=>{
  const s=await setup(()=>({ok:true}));
  const t=s.target();
  assert.equal(s.model.canPinConversation(t),true);
  assert.equal(s.model.canUnpinConversation(t),false);
  assert.equal(await s.model.pinConversation(t),true);
  assert.equal(s.model.isPinnedConversation(t),true);
  assert.equal(s.model.canPinConversation(t),false);
  assert.equal(s.model.canUnpinConversation(t),true);
  assert.equal(await s.model.pinConversation(t),false);
  assert.equal(await s.model.unpinConversation(t),true);
  assert.equal(s.model.isPinnedConversation(t),false);
  assert.equal(s.model.canPinConversation(t),true);
  // Existing legacy leader starts pinned and can be unpinned immediately via DELETE /pin.
  const lead=s.target(3);
  assert.equal(s.model.isPinnedConversation(lead),true);
  assert.equal(s.model.canUnpinConversation(lead),true);
  assert.equal(await s.model.unpinConversation(lead),true);
  assert.equal(s.model.isPinnedConversation(lead),false);
  assert.deepEqual(s.calls.map(c=>[c.method,c.path,c.body]),[
    ['POST','/api/v1/assistant/conversations/inbox-item/pin',{}],
    ['DELETE','/api/v1/assistant/conversations/inbox-item/pin',{}],
    ['DELETE','/api/v1/assistant/conversations/lead/pin',{}]]);
  assert.ok(s.calls.every(c=>c.headers?.['X-Persona-Manager']==='assistant'));
});
test('unsupported hub hides pin actions with zero speculative writes',async()=>{
  const legacy=await setup(undefined,['direction_sessions'],{conversation_pins_supported:false});
  const ordinary=legacy.target(2), lead=legacy.target(3);
  assert.equal(legacy.model.canPinConversation(ordinary),false);
  assert.equal(legacy.model.canUnpinConversation(lead),false);
  assert.equal(await legacy.model.pinConversation(ordinary),false);
  assert.equal(await legacy.model.unpinConversation(lead),false);
  assert.equal(legacy.calls.length,0);
});
test('pin route errors map cleanly without corrupting local pin state',async()=>{
  let fail={code:'conversation_pin_limit',status:409};const s=await setup(()=>{throw Object.assign(new Error(fail.code),fail)});
  assert.equal(await s.model.pinConversation(s.target()),false);
  assert.equal(s.model.notice,'phone_chat_pin_limit');
  assert.equal(s.model.isPinnedConversation(s.target()),false);
  fail={code:'route_not_found',status:404};
  assert.equal(await s.model.pinConversation(s.target()),false);
  assert.equal(s.model.notice,'phone_chat_pins_unavailable');
  assert.equal(s.model.canChangeChat(s.target()),true);
  fail={code:'result_unknown',status:502,resultUnknown:true};
  assert.equal(await s.model.pinConversation(s.target()),false);
  assert.equal(s.model.notice,'result_unknown');
  assert.equal(s.model.isPinnedConversation(s.target()),false);
});
test('pinning a grouped resident chat atomically strips its sidebar group tag and moves it to Pinned',async()=>{
  const s=await setup(()=>({ok:true}),['direction_sessions'],{
    leaders:['lead','inbox-item'],
    pinned_conversations:[{conversation_id:'lead',machine_id:'studio'}],
    conversation_groups:[{tag:'Work',color:'blue'}]
  });
  s.rows[2]=conversation('inbox-item','studio',{tags:['Work','keep']});
  s.client.conversations=s.rows;
  const groupedTarget=new ChatActionTarget(s.client,s.rows[2]);
  assert.equal(s.model.isPinnedConversation(groupedTarget),false);
  assert.equal(s.model.canPinConversation(groupedTarget),true);
  assert.equal(await s.model.pinConversation(groupedTarget),true);
  assert.equal(s.model.isPinnedConversation(groupedTarget),true);
  assert.deepEqual(s.client.conversations[2].readData().tags,['keep']);
});

test('archive, pinConversation, and unpinConversation honor optional extraAdmit before and during dispatch',async()=>{
  const s=await setup(()=>({ok:true}));
  const archivedFlags=[];
  s.client.setConversationArchived=(m,sid,val)=>archivedFlags.push([m,sid,val]);
  const ordinary=s.target(2);
  const pinned=s.target(3);

  // Refused pre-write: zero network calls, zero optimistic hidden/setConversationArchived side effects.
  assert.equal(await s.model.archive(ordinary,()=>false),undefined);
  assert.equal(await s.model.pinConversation(ordinary,()=>false),false);
  assert.equal(await s.model.unpinConversation(pinned,()=>false),false);
  assert.equal(s.calls.length,0);
  assert.deepEqual(s.model.hidden,[]);
  assert.deepEqual(archivedFlags,[]);

  // Dynamic fence turning false right before transport admission (e.g. optimistic unpin or overlay close).
  let checks=0;
  const allowFirstThenDeny=()=>++checks<=2;
  const refusedDuringTransport=await s.model.archive(ordinary,allowFirstThenDeny);
  assert.equal(refusedDuringTransport,undefined);
  assert.equal(s.calls.length,0);
  assert.deepEqual(s.model.hidden,[]);
  assert.deepEqual(archivedFlags,[['studio','inbox-item',true],['studio','inbox-item',false]]);

  // Passing extraAdmit=true succeeds normally and forwards through pin/unpin/archive.
  assert.equal(await s.model.pinConversation(ordinary,()=>true),true);
  assert.equal(await s.model.unpinConversation(ordinary,()=>true),true);
  assert.ok(await s.model.archive(ordinary,()=>true));
  assert.equal(s.calls.length,3);
});

