import { planIsPendingStart, planTaskIsDeferred } from '../core/ExecutionPermission';
import { ResourceRow, Wire } from './Wire';
import { extractDriverDescriptor, resolveDriverDisplayTitle } from '../core/DriverDescriptor';
import { TodoWorkspaceItem, TodoWorkspaceAgent, relatedTodoMembers } from './TodoWorkspace';
import type {
  ConversationTray,
  ConversationTrayEntries,
  ConversationTrayEntry,
  ConversationTrayRow
} from './ConversationTrayWire';

type Fields = Record<string,Object>;
const hour = 60*60*1000;
function date(value:string):number { return Date.parse(value) || 0; }
function pair(machine:string, session:string):string { return JSON.stringify([machine,session]); }

export class TrayRequest {
  machine:string;
  session:string;
  id:string;
  title:string;
  at:number;
  direct:boolean;
  delegating:boolean;
  constructor(machine:string,session:string,id:string,title:string,at:number,direct:boolean,delegating:boolean=false) {
    this.machine=machine; this.session=session; this.id=id; this.title=title; this.at=at; this.direct=direct; this.delegating=delegating;
  }
}

export class TaskTrayRow {
  id:string;
  kind:string;
  bucket:string;
  status:string;
  title:string;
  note:string;
  data:Fields;
  resource:ResourceRow|undefined;
  at:number=0;
  rank:number=0;
  order:number=0;
  groupHeading:string='';
  agentCount:number=0;
  waitingForOwner:boolean=false;
  wireKey:string='';
  rootKey:string='';
  uncounted:boolean=false;
  fresh:boolean=false;
  constructor(kind:string,id:string,bucket:string,status:string,title:string,note:string,data:Fields,resource?:ResourceRow) {
    this.kind=kind; this.id=id; this.bucket=bucket; this.status=status; this.title=title; this.note=note; this.data=data; this.resource=resource;
  }
  key():string { return this.kind+':'+this.id; }
}

function heldForBriefing(todo:TodoWorkspaceItem):boolean {
  if (todo.isDone()) return false;
  const raw=todo.data(), closedBy=Wire.text(raw,'done_by');
  const cancelled=!!todo.cancelledAt || closedBy==='cancelled' || (closedBy==='review' && Wire.text(todo.supervision,'state')==='cancelled');
  if (cancelled) return false;
  const verdict=Wire.text(todo.ask,'verdict'), askedAt=Wire.text(todo.ask,'asked_at');
  if (!verdict || !askedAt || Wire.text(todo.ask,'outcome')!=='decide' || !Wire.bool(todo.ask,'for_briefing')) return false;
  return todo.hubView?.reason !== 'owner_decides';
}

function statusOf(todo:TodoWorkspaceItem, agents:TodoWorkspaceAgent[], lookup:Map<string,ResourceRow>):string {
  if (todo.startError) return 'failed';
  if (todo.isDone()) return 'done';
  if (!agents.length) {
    if (todo.childSummaryWorking > 0) return 'working';
    if (todo.hubView && todo.hubView.stepsTotal > 0) {
      if (todo.hubView.section === 'working' || todo.hubView.phase === 'working') return 'working';
      if (todo.hubView.section === 'waiting' || todo.hubView.phase === 'waiting') return 'waiting';
    }
    return 'not_started';
  }
  const states=new Set<string>();
  for (const a of agents) {
    const row=lookup.get(pair(a.machineId,a.sessionId));
    if (!row || a.startError) continue;
    const data=row.data(), state=row.state, work=Wire.object(data,'work');
    const stoppedWithError=(state==='idle' || state==='unread') && !!Wire.text(data,'turn_error');
    if (state==='needs_you') return 'needs_you';
    if (stoppedWithError && Wire.text(data,'turn_error_kind')==='usage_limit') states.add('usage_limit');
    else if (stoppedWithError && !Wire.bool(work,'deferred')) states.add('interrupted');
    else if (state==='working' || Wire.bool(data,'starting')) states.add('working');
    else if (state==='unread') states.add('unread');
    else if (state==='waiting' || Wire.bool(data,'background_working') || Wire.text(work,'phase')==='blocked' &&
      ['agent','external','transient'].includes(Wire.text(work,'on'))) states.add('waiting');
    else states.add(state);
  }
  if (states.has('interrupted') && !states.has('working') && !states.has('waiting') && Wire.text(todo.supervision,'state')!=='parked') return 'interrupted';
  return ['usage_limit','unread','working','waiting'].find((key:string) => states.has(key)) || 'followup';
}

function activeChildTrayStatus(parentId:string, todos:TodoWorkspaceItem[], lookup:Map<string,ResourceRow>):string {
  let rolled='';
  for (const child of todos) {
    if (child.partOf!==parentId || child.id===parentId || child.isDone() || child.id.startsWith('todo_od_')) continue;
    const st=statusOf(child,child.activeAgents(),lookup);
    if (st==='working') return 'working';
    if (st==='waiting') rolled='waiting';
  }
  return rolled;
}

function lastMoved(todo:TodoWorkspaceItem, lookup:Map<string,ResourceRow>):number {
  const reviews=Wire.rows(todo.supervision,'reviews'), latest=reviews[reviews.length-1] || {};
  let at=Math.max(...[todo.createdAt,todo.updatedAt,todo.doneAt,todo.reopenedAt,Wire.text(todo.supervision,'updated_at'),
    Wire.text(Wire.object(todo.supervision,'progress'),'at'),Wire.text(latest,'at'),Wire.text(todo.delivery,'at'),Wire.text(todo.ask,'asked_at')].map(date));
  for (const a of todo.agents) {
    const row=lookup.get(pair(a.machineId,a.sessionId));
    if (!row || a.releasedAt) continue;
    const raw=row.data(); at=Math.max(at,date(Wire.text(raw,'updated_at')),date(Wire.text(raw,'state_since')));
  }
  return at;
}

function closingTime(todo:TodoWorkspaceItem, last:number):number {
  if (todo.doneAt) return date(todo.doneAt);
  if (todo.kind==='concern') return 0;
  const reviews=Wire.rows(todo.supervision,'reviews'), review=reviews[reviews.length-1] || {};
  if (Wire.text(todo.supervision,'state')==='accepted' && Wire.text(review,'verdict')==='accepted') return date(Wire.text(review,'at')) || last;
  if (Wire.text(todo.delivery,'state')==='live') return date(Wire.text(todo.delivery,'at')) || last;
  return todo.hubView?.section==='done' ? last : 0;
}

function taskNote(todo:TodoWorkspaceItem, sessions:ResourceRow[]):string {
  if (todo.startError) return todo.startError;
  if (todo.doneReason) return todo.doneReason;
  if (todo.hubView?.line) return todo.hubView.line;
  const gate=Wire.text(todo.delivery,'gate');
  if (gate) return gate;
  for (const row of sessions) {
    const data=row.data(), note=Wire.text(data,'last_text') || Wire.text(Wire.object(data,'activity'),'text');
    if (note) return note;
  }
  return todo.notes;
}

function independentAgentRows(todos: TodoWorkspaceItem[], lookup: Map<string,ResourceRow>, folded: Set<string>,
  asking?: Map<string,number>): TaskTrayRow[] {
  const rows: TaskTrayRow[] = [];
  const manual=new Set<string>(todos.filter((t:TodoWorkspaceItem) => !t.origin).map((t:TodoWorkspaceItem) => t.id));
  for (const key of lookup.keys()) {
    const s=lookup.get(key); if (!s) continue;
    const d=s.data(), tagged=Wire.text(Wire.object(d,'todo'),'id');
    if (Wire.bool(d,'assistant') || !['needs_you','working'].includes(s.state) || folded.has(key) || (tagged && !manual.has(tagged))) continue;
    if (Wire.bool(d,'archived') || Wire.bool(d,'muted') || Wire.bool(d,'deleted')) continue;
    const parent=Wire.text(d,'parent_session_id') || Wire.text(Wire.object(d,'parent'),'session_id');
    if (parent && lookup.has(pair(s.machine,parent)) && s.state!=='needs_you' && ['needs_you','working'].includes(lookup.get(pair(s.machine,parent))?.state || '')) continue;
    const waits=s.state==='needs_you';
    if (waits && asking && !asking.has(key)) continue;
    const row=new TaskTrayRow('agent',key,waits ? 'needs':'progress',s.state,s.title,'',d,s);
    row.order=waits ? 0 : 5; row.at=waits ? asking?.get(key) || 0 : date(Wire.text(d,'state_since')); rows.push(row);
  }
  return rows;
}

export interface BoardDetails {
  requests: TrayRequest[];
  plans: Fields;
  machineName: (id: string) => string;
  orphanedLine: (reason: string) => string;
}

function boardAgentName(session: ResourceRow): string {
  const data = session.data();
  const agent = Wire.text(data, 'agent').trim();
  const sourceKind = Wire.text(data, 'source_kind').trim();
  const driver = extractDriverDescriptor(data);
  if (!driver && !agent && !sourceKind) return 'Claude';
  return resolveDriverDisplayTitle({
    agent,
    launcher: Wire.text(data, 'launcher').trim(),
    agentLabel: Wire.text(data, 'agent_label').trim(),
    sourceKind,
    driver
  }, 'compact') || 'Claude';
}

function boardFolder(path: string): string {
  const parts=path.split('/').filter((part:string) => !!part);
  return parts[parts.length-1] || '';
}

function boardQuestion(sessions: ResourceRow[], requests: TrayRequest[]): string {
  const keys=new Set<string>(sessions.map((s:ResourceRow) => pair(s.machine,s.session || s.id)));
  const pending=requests.filter((request:TrayRequest) => keys.has(pair(request.machine,request.session)) && !!request.title.trim());
  pending.sort((a:TrayRequest,b:TrayRequest) => a.at-b.at || a.id.localeCompare(b.id));
  return pending[0]?.title.trim().split(/\s*\n\s*/).join(' ') || '';
}

function boardSubtitle(todo: TodoWorkspaceItem, sessions: ResourceRow[], planned: Fields, state: string, details: BoardDetails): string {
  const priorities=['needs_you','unread','working','idle','unknown','offline'];
  const priority=(s:ResourceRow):number => { const ix=priorities.indexOf(s.state); return ix<0 ? 4 : ix; };
  const lead=sessions.slice().sort((a:ResourceRow,b:ResourceRow) => priority(a)-priority(b) ||
    date(Wire.text(b.data(),'updated_at'))-date(Wire.text(a.data(),'updated_at')))[0];
  const first=todo.activeAgents()[0] || todo.agents[0];
  const machine=first?.machineId || Wire.text(planned,'machine'), folder=boardFolder(first ? first.cwd : Wire.text(planned,'cwd'));
  const place=[machine ? details.machineName(machine) : '',folder,lead ? boardAgentName(lead) : ''].filter((s:string) => !!s).join(' · ');
  const data=lead?.data() || {}, words=Wire.text(data,'last_text').trim(), step=Wire.text(data,'activity').trim();
  const failure=todo.startError || (!todo.agents.length ? Wire.text(planned,'error') : '');
  const question=state==='needs_you' ? boardQuestion(sessions,details.requests) : '';
  const raw=todo.data(), orphan=Wire.object(raw,'orphaned');
  if (!failure && !question && state!=='needs_you' && !todo.isDone() && Wire.has(raw,'orphaned') && raw['orphaned'] &&
      typeof raw['orphaned']==='object' && !Array.isArray(raw['orphaned'])) {
    return [details.orphanedLine(Wire.text(orphan,'reason')),place].filter((s:string) => !!s).join(' · ');
  }
  const progress=step && (state==='working' || !words) ? step : words;
  return [place,failure || question || progress].filter((s:string) => !!s).join(' · ');
}

/** The board keeps every task handed out by this conversation, including older finished work. */
export function assistantBoardRows(directory: Fields[], sessions: ResourceRow[], manager: string, group: string,
  conversation: string, main: string, details?: BoardDetails): TaskTrayRow[] {
  if (!conversation) return [];
  const lookup = new Map<string,ResourceRow>();
  for (const row of sessions) {
    if (row.manager === manager && (!row.group || row.group === group)) lookup.set(pair(row.machine,row.session || row.id),row);
  }
  const todos = directory.filter((raw: Fields) => !!Wire.text(raw,'id') && Wire.text(raw,'manager',manager) === manager)
    .map((raw: Fields) => new TodoWorkspaceItem(raw,manager));
  const folded = new Set<string>(), rows: TaskTrayRow[] = [];
  const plans = details?.plans || {};
  const planTasks = new Map<string,Fields>();
  for (const key of Object.keys(plans)) {
    const plan=Wire.record(plans[key]);
    if (Wire.text(plan,'state')!=='dismissed') for (const task of Wire.rows(plan,'tasks')) {
      const id=Wire.text(task,'todo_id'); if (id && !planTasks.has(id)) planTasks.set(id,task);
    }
  }
  for (const todo of todos) {
    const active=todo.activeAgents();
    if (todo.origin && !todo.isDone()) for (const agent of active) folded.add(pair(agent.machineId,agent.sessionId));
    if (todo.origin !== conversation) continue;
    const ownPlan=Wire.record(plans[todo.planId]);
    const planned=Wire.rows(ownPlan,'tasks').find((task:Fields) => Wire.text(task,'todo_id')===todo.id) || planTasks.get(todo.id) || {};
    let status=statusOf(todo,active,lookup);
    if (status==='not_started' && !todo.isDone()) {
      const rolled=activeChildTrayStatus(todo.id,todos,lookup);
      if (rolled) status=rolled;
    }
    if (status==='not_started' && !todo.agents.length && Wire.text(planned,'error')) status='failed';
    else if (!todo.isDone() && status!=='failed' && Wire.text(todo.ask,'asked_at')) status='needs_you';
    const linked:ResourceRow[]=[];
    for (const agent of active) { const session=lookup.get(pair(agent.machineId,agent.sessionId)); if (session) linked.push(session); }
    const data=todo.data(), resource=ResourceRow.from(data,'todo'); resource.manager=manager; resource.group=group;
    const note=details ? boardSubtitle(todo,linked,planned,status,details) : '';
    const row = new TaskTrayRow('todo',todo.id,'',status,todo.title,note,data,resource);
    row.at=date(todo.createdAt); rows.push(row);
  }
  rows.sort((a:TaskTrayRow,b:TaskTrayRow) => b.at-a.at || a.id.localeCompare(b.id));
  if (conversation === main) {
    const agents=independentAgentRows(todos,lookup,folded);
    agents.sort((a:TaskTrayRow,b:TaskTrayRow) => a.order-b.order || b.at-a.at || a.id.localeCompare(b.id));
    for (const agent of agents) {
      const row=agent.resource;
      if (details && row) {
        const data=row.data();
        const question=row.state==='needs_you' ? boardQuestion([row],details.requests) : '';
        agent.note=[details.machineName(row.machine),boardFolder(Wire.text(data,'cwd')),boardAgentName(row),
          question || Wire.text(data,'last_text').trim()].filter((v:string) => !!v).join(' · ');
      }
      rows.push(agent);
    }
  }
  for (const row of rows) {
    if (row.status === 'needs_you') row.bucket='needs';
    else if (['done','failed','unread'].includes(row.status)) row.bucket=row.status;
    else if (['followup','interrupted','usage_limit'].includes(row.status)) row.bucket='followup';
    else row.bucket='working';
  }
  return rows;
}

/** Projects the main supervisor's directory or an ordinary conversation's own slots using the same links as iOS. */
export function assistantTrayRows(directory:Fields[], sessions:ResourceRow[], items:Fields[], plans:Fields, requests:TrayRequest[],
  manager:string,group:string,conversation:string,main:string,now:number):TaskTrayRow[] {
  if (!conversation) return [];
  const isMain=!!main && main===conversation, lookup=new Map<string,ResourceRow>(), rows:TaskTrayRow[]=[];
  for (const row of sessions) {
    if (row.manager===manager && (!row.group || row.group===group)) lookup.set(pair(row.machine,row.session || row.id),row);
  }
  const cards=new Map<string,string>(), slots=new Map<string,string>(), dates=new Map<string,number>(), todoPlans=new Map<string,Fields>();
  const todos=directory.filter((t:Fields) => !!Wire.text(t,'id') && Wire.text(t,'manager',manager)===manager).map((t:Fields) => new TodoWorkspaceItem(t,manager));
  for (const id of Object.keys(plans).sort()) {
    const plan=Wire.record(plans[id]);
    if (Wire.text(plan,'conversation')!==conversation) continue;
    Wire.rows(plan,'tasks').forEach((task:Fields,index:number) => {
      const id=Wire.text(task,'todo_id'); if (!id || slots.has(id)) return;
      slots.set(id,'plan:'+Wire.text(plan,'id')+':'+String(index)); dates.set(id,date(Wire.text(plan,'created_at'))); todoPlans.set(id,task);
    });
  }
  for (const item of items) if (['task','receipt','report','review'].includes(Wire.text(item,'kind'))) cards.set(Wire.text(item,'ref'),Wire.text(item,'at'));
  const included=todos.filter((t:TodoWorkspaceItem) => isMain || t.origin===conversation || slots.has(t.id) || cards.has(t.id));
  const when=(t:TodoWorkspaceItem):number => dates.get(t.id) ?? (date(t.createdAt) || date(cards.get(t.id) || ''));
  const slot=(t:TodoWorkspaceItem):string => slots.get(t.id) || 'task:'+t.id;
  const home=new Map<string,string>(), folded=new Set<string>();
  for (const t of included.slice().sort((a:TodoWorkspaceItem,b:TodoWorkspaceItem) => when(a)-when(b) || slot(a).localeCompare(slot(b)))) {
    if (t.isDone()) continue;
    for (const agent of t.activeAgents()) {
      const key=pair(agent.machineId,agent.sessionId), linked=lookup.get(key);
      if (!home.has(key) || (linked && Wire.text(Wire.object(linked.data(),'todo'),'id')===t.id)) home.set(key,t.id);
    }
  }
  const asking=new Map<string,number>(), routed=new Set<string>(), userCards=new Set<string>();
  for (const req of requests) {
    const key=pair(req.machine,req.session); routed.add(key);
    if (req.delegating) continue;
    userCards.add(key);
    if (!isMain || req.direct) asking.set(key,Math.min(asking.get(key) ?? req.at,req.at));
  }
  for (const todo of included) {
    const active=todo.isDone() ? [] : todo.activeAgents(), own=active.filter((a:TodoWorkspaceAgent) => home.get(pair(a.machineId,a.sessionId))===todo.id);
    let status=statusOf(todo,active,lookup);
    if (status==='not_started' && !todo.isDone()) {
      const rolled=activeChildTrayStatus(todo.id,todos,lookup);
      if (rolled) status=rolled;
    }
    if (status==='not_started' && !todo.agents.length && Wire.text(todoPlans.get(todo.id) || {},'error')) status='failed';
    if (status==='needs_you' && own.length<active.length) {
      const ownStatus=statusOf(todo,own,lookup); status=ownStatus==='not_started' ? 'working' : ownStatus;
    }
    const nowAsks=own.map((a:TodoWorkspaceAgent) => asking.get(pair(a.machineId,a.sessionId))).filter((at:number|undefined):boolean => at!==undefined);
    const heldDelivery=todo.isDone() ? false : Wire.text(todo.delivery,'unblock')==='user' && ['pr','merged','off'].includes(Wire.text(todo.delivery,'state'));
    const briefingHeld=heldForBriefing(todo) && !nowAsks.length && !heldDelivery;
    if (briefingHeld && !['working','waiting'].includes(status)) {
      for (const agent of active) folded.add(pair(agent.machineId,agent.sessionId));
      continue;
    }
    const last=lastMoved(todo,lookup), closed=closingTime(todo,last), sup=todo.supervision;
    const review=Wire.text(sup,'state'), reviewAt=date(Wire.text(sup,'pending_since'));
    const reviewing=!todo.isDone() && review==='pending_review' && reviewAt>0 && now-reviewAt<hour;
    const ask=!todo.isDone() && !!Wire.text(todo.ask,'verdict') && !!Wire.text(todo.ask,'asked_at');
    const outcome=Wire.text(todo.ask,'outcome');
    const directDecision=!todo.isDone() && (['user_check','needs_user'].includes(review) ||
      ask && (!!Wire.text(todo.ask,'question') || (Array.isArray(todo.ask['options']) && (todo.ask['options'] as Object[]).length>0) ||
        !outcome || outcome==='decide' || !!Wire.text(todo.ask,'why_owner')));
    const decide=!briefingHeld && (ask || !todo.isDone() && (['user_check','needs_user'].includes(review) || review==='pending_review' && !reviewing));
    const held=!todo.isDone() && Wire.text(todo.delivery,'unblock')==='user' && ['pr','merged','off'].includes(Wire.text(todo.delivery,'state'));
    const failed=status==='failed', supervised=!!Wire.text(sup,'supervisor').trim();
    const sessionKeys=own.map((a:TodoWorkspaceAgent)=>pair(a.machineId,a.sessionId));
    const supervisorHoldsAll=supervised && sessionKeys.some((key:string)=>routed.has(key)) &&
      !sessionKeys.some((key:string)=>userCards.has(key));
    const legacyWaits=briefingHeld ? false : failed ? !supervised : ['needs_you','interrupted'].includes(status) && !supervisorHoldsAll;
    const replaced=failed && relatedTodoMembers(todos,todo).some((other:TodoWorkspaceItem) => other.id!==todo.id && !!other.doneAt && !other.startError);
    const stale=todo.hubView?.section==='shelved' || (!todo.hubView && todo.kind!=='concern' && (todo.origin || todo.agents.length) &&
      !(todo.dueBy>=now) && ['not_started','followup','waiting'].includes(status) && !todo.prUrl && !review && now-last>=48*hour);
    let bucket='progress', order=4;
    if (nowAsks.length && (!isMain || !failed)) { bucket='needs'; order=0; }
    else if (legacyWaits || held || decide) {
      // These entries belong to Needs You in a regular conversation. Its main supervisor only shows direct decisions.
      if (isMain && (failed || !held && !directDecision)) {
        for (const agent of active) folded.add(pair(agent.machineId,agent.sessionId));
        continue;
      }
      if (failed && (replaced || now-last>=48*hour)) continue;
      bucket='needs'; order=2;
    }
    else if (closed && !reviewing) { if (!todo.origin || now-closed>=24*hour) continue; bucket='done'; }
    else if (stale && !reviewing) { bucket='shelved'; }
    for (const a of active) folded.add(pair(a.machineId,a.sessionId));
    const raw=Wire.parse(todo.raw), resource=ResourceRow.from(raw,'todo'); resource.manager=manager; resource.group=group;
    const linked:ResourceRow[]=[]; for(const a of active) { const row=lookup.get(pair(a.machineId,a.sessionId)); if(row) linked.push(row); }
    const row=new TaskTrayRow('todo',todo.id,bucket,held ? 'needs_you' : status,todo.title,taskNote(todo,linked),raw,resource);
    row.agentCount=active.length;
    if (row.status === 'needs_you') {
      const request = requests.filter((req:TrayRequest) => !req.delegating && active.some((agent:TodoWorkspaceAgent) =>
        agent.machineId===req.machine && agent.sessionId===req.session)).sort((a:TrayRequest,b:TrayRequest) => a.at-b.at || a.id.localeCompare(b.id))
        .find((req:TrayRequest) => !!req.title.trim());
      row.note=request?.title.trim().split(/\s*\n\s*/).join(' ') || '';
      row.waitingForOwner=!row.note;
    }
    row.order=order; row.at=nowAsks.length ? Math.min(...nowAsks as number[]) : bucket==='done' ? closed : when(todo);
    const ranking=['needs_you','interrupted','usage_limit','owner_review','failed','working','waiting','not_started','unread','followup','done'];
    row.rank=ranking.indexOf(['not_started','followup','unread'].includes(status) && (review==='pending_review' || ask) ? 'owner_review' : status); rows.push(row);
  }
  if (isMain) rows.push(...independentAgentRows(todos,lookup,folded,asking));
  for (const id of Object.keys(plans).sort()) {
    const plan=Wire.record(plans[id]), origin=Wire.text(plan,'conversation');
    if (!origin || Wire.text(plan,'id')!==id || !planIsPendingStart(plan) ||
        Wire.text(plan,'manager',manager)!==manager || Wire.text(plan,'group',group)!==group ||
        origin!==conversation && (!isMain || Wire.text(plan,'space')==='health')) continue;
    const tasks=Wire.rows(plan,'tasks');
    const first=tasks.find((task: Fields) => planTaskIsDeferred(task)) || tasks[0] || {};
    const row=new TaskTrayRow('plan',id,'needs','plan',Wire.text(first,'title'),Wire.text(first,'prompt'),plan);
    row.order=1; row.at=date(Wire.text(plan,'created_at')); rows.push(row);
  }
  for (const item of items) {
    const kind=Wire.text(item,'kind'), ref=Wire.text(item,'ref'), id=Wire.text(item,'id'), body=Wire.object(item,'body');
    if (!id || !ref) continue;
    if(kind==='message' && !Wire.text(item,'sent_at') && !Wire.text(item,'filed_at') && !Wire.text(body,'sent_at') && !Wire.text(body,'filed_at') && !Wire.text(body,'dismissal_id') && !Wire.text(body,'dismissed_at')) {
      const row=new TaskTrayRow('message',id,'needs','message',[Wire.text(body,'sender'),Wire.text(body,'chat')].filter((s:string) => !!s).join(' · '),(Wire.text(body,'text') || Wire.text(body,'quote')).split('\n')[0],item);
      row.order=3; row.at=date(Wire.text(item,'at')); rows.push(row);
    }
  }
  const sorted=rows.sort((a:TaskTrayRow,b:TaskTrayRow) => a.order-b.order || (a.order===0 ? a.at-b.at : a.rank-b.rank) || (a.order<=1 ? a.at-b.at : b.at-a.at));
  if (!isMain) return sorted;
  const groups=new Map<string,TaskTrayRow[]>();
  groups.set('',[]);
  for (const row of sorted.filter((r:TaskTrayRow) => r.bucket==='needs')) {
    const origin=row.kind==='todo' ? Wire.text(row.data,'origin') : '', group=origin && origin!==conversation ? origin : '';
    const members=groups.get(group) || [];
    members.push(row); groups.set(group,members);
  }
  const needs:TaskTrayRow[]=[];
  const grouped=Array.from(groups.values()).filter((m:TaskTrayRow[]) => m.length>0).length>1;
  for (const id of groups.keys()) {
    const members=groups.get(id) || []; if (grouped && id && members.length) members[0].groupHeading=id;
    needs.push(...members);
  }
  return needs.concat(sorted.filter((r:TaskTrayRow) => r.bucket!=='needs'));

}

export interface TraySyncSnapshot {
  readonly tray: ConversationTray;
}

export interface TraySyncDecision {
  readonly accepted: boolean;
  readonly snapshot?: TraySyncSnapshot;
}

export interface TrayEntryBucketResult {
  readonly n: number;
  readonly rows: TaskTrayRow[];
  readonly shelved: TaskTrayRow[];
  readonly more: number;
  readonly fromServer: boolean;
}

export interface TraySnapshotProjection {
  readonly source: 'server' | 'partial' | 'fallback';
  readonly epoch: string;
  readonly rev: number;
  readonly asOf: number;
  readonly needsRows: TaskTrayRow[];
  readonly running: TrayEntryBucketResult;
  readonly verify: TrayEntryBucketResult;
  readonly parked: TrayEntryBucketResult;
  readonly review: TrayEntryBucketResult;
  readonly finished: TrayEntryBucketResult;
  readonly rows: TaskTrayRow[];
}

function parseServerRowList(rawRows: Object | undefined): ConversationTrayRow[] | undefined {
  if (!Array.isArray(rawRows)) return undefined;
  const out: ConversationTrayRow[] = [];
  for (const entry of rawRows as Object[]) {
    const rec = Wire.record(entry);
    const key = Wire.text(rec, 'key').trim();
    if (!key) continue;
    const row: ConversationTrayRow = { key };
    const root = Wire.text(rec, 'root').trim();
    if (root) row.root = root;
    if (rec['uncounted'] === true) row.uncounted = true;
    if (rec['fresh'] === true) row.fresh = true;
    out.push(row);
  }
  return out;
}

function parseServerTrayEntry(raw: Object | undefined): ConversationTrayEntry | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = raw as Fields;
  const rawN = rec['n'];
  if (typeof rawN !== 'number' || !Number.isInteger(rawN) || rawN < 0) return undefined;
  const out: ConversationTrayEntry = { n: rawN };
  const rows = parseServerRowList(rec['rows']);
  if (rows && rows.length > 0) out.rows = rows;
  const shelved = parseServerRowList(rec['shelved']);
  if (shelved && shelved.length > 0) out.shelved = shelved;
  const rawMore = rec['more'];
  if (rawMore !== undefined) {
    if (typeof rawMore !== 'number' || !Number.isInteger(rawMore) || rawMore < 0) return undefined;
    if (rawMore > 0) out.more = rawMore;
  }
  return out;
}

/** Validates and parses a hub-authored `ConversationTray` wire payload (`undefined` when invalid/absent). */
export function parseConversationTray(raw: Object | undefined | null): ConversationTray | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = raw as Fields;
  const epoch = Wire.text(rec, 'epoch').trim();
  const revRaw = rec['rev'];
  const asOfRaw = rec['as_of'];
  const entriesObj = rec['entries'];
  if (!epoch ||
    typeof revRaw !== 'number' || !Number.isInteger(revRaw) || revRaw < 0 ||
    typeof asOfRaw !== 'number' || !Number.isInteger(asOfRaw) || asOfRaw < 0 ||
    !entriesObj || typeof entriesObj !== 'object' || Array.isArray(entriesObj)) {
    return undefined;
  }
  const rawEntries = entriesObj as Fields;
  const entries: ConversationTrayEntries = {};
  const running = parseServerTrayEntry(rawEntries['running']);
  if (running) entries.running = running;
  const verify = parseServerTrayEntry(rawEntries['verify']);
  if (verify) entries.verify = verify;
  const parked = parseServerTrayEntry(rawEntries['parked']);
  if (parked) entries.parked = parked;
  const review = parseServerTrayEntry(rawEntries['review']);
  if (review) entries.review = review;
  const finished = parseServerTrayEntry(rawEntries['finished']);
  if (finished) entries.finished = finished;
  return {
    epoch,
    rev: revRaw,
    as_of: asOfRaw,
    entries
  };
}

/**
 * Monotonic snapshot guard (`#25810`):
 * A new `epoch` replaces the kept tray regardless of `rev` (manager restart resets `rev` to 0);
 * within the same `epoch`, a lower or equal `rev` loses to the kept snapshot.
 */
export function acceptConversationTray(
  current: TraySyncSnapshot | undefined,
  incoming: ConversationTray | undefined | null
): TraySyncDecision {
  if (!incoming || !incoming.epoch || !Number.isInteger(incoming.rev) || incoming.rev < 0) {
    return { accepted: false, snapshot: current };
  }
  if (!current || current.tray.epoch !== incoming.epoch) {
    return { accepted: true, snapshot: { tray: incoming } };
  }
  if (incoming.rev <= current.tray.rev) {
    return { accepted: false, snapshot: current };
  }
  return { accepted: true, snapshot: { tray: incoming } };
}

/** Canonical wire key (`task:<id>`, `agent:<machine>/<session>`, `plan:<id>`, `message:<id>`, `card:<id>`) for a `TaskTrayRow`. */
export function trayWireKeyForRow(row: TaskTrayRow): string {
  if (row.wireKey) return row.wireKey;
  if (row.kind === 'todo') return 'task:' + row.id;
  if (row.kind === 'agent') {
    const parsedAgentKey = wireAgentKeyFromLegacy(row.id);
    return parsedAgentKey || 'agent:' + row.id;
  }
  if (row.kind === 'plan') return 'plan:' + row.id;
  if (row.kind === 'message') return 'message:' + row.id;
  if (row.kind === 'card') return 'card:' + row.id;
  return row.key();
}

interface WireKeyParts {
  readonly kind: string;
  readonly rawId: string;
}

function wireAgentKeyFromLegacy(legacyId: string): string {
  if (legacyId.startsWith('[')) {
    try {
      const raw: Object = JSON.parse(legacyId) as Object;
      if (Array.isArray(raw)) {
        const arr: Object[] = raw as Object[];
        if (arr.length >= 2) {
          return 'agent:' + String(arr[0]) + '/' + String(arr[1]);
        }
      }
    } catch (_) {}
  }
  return '';
}

function parseWireKeyParts(wireKey: string): WireKeyParts {
  const colon = wireKey.indexOf(':');
  if (colon <= 0) return { kind: 'todo', rawId: wireKey };
  return { kind: wireKey.slice(0, colon), rawId: wireKey.slice(colon + 1) };
}

function resolveServerBucketTodoStatus(bucket: string, currentStatus: string, todo?: TodoWorkspaceItem): string {
  const supState = todo ? Wire.text(todo.supervision, 'state') : '';
  if (todo?.startError) return 'failed';
  if (bucket === 'verify') return 'checking';
  if (bucket === 'done' || todo?.isDone()) return 'done';
  if (bucket === 'review' || supState === 'pending_review') return 'followup';
  if (bucket === 'parked' || supState === 'parked') return 'waiting';
  if (currentStatus) return currentStatus;
  if (todo) return todo.activeAgents().length > 0 ? 'working' : 'not_started';
  return 'working';
}

function cloneTrayRowWithMeta(base: TaskTrayRow, wireRow: ConversationTrayRow, bucket: string, todo?: TodoWorkspaceItem): TaskTrayRow {
  const status = base.kind === 'todo' ? resolveServerBucketTodoStatus(bucket, base.status, todo) : base.status;
  const copy = new TaskTrayRow(base.kind, base.id, bucket, status, base.title, base.note, base.data, base.resource);
  copy.at = base.at;
  copy.rank = base.rank;
  copy.order = base.order;
  copy.groupHeading = base.groupHeading;
  copy.agentCount = base.agentCount;
  copy.waitingForOwner = base.waitingForOwner;
  copy.wireKey = wireRow.key;
  copy.rootKey = wireRow.root || '';
  copy.uncounted = wireRow.uncounted === true;
  copy.fresh = wireRow.fresh === true;
  return copy;
}

function buildRowFromDirectoryIndex(
  wireRow: ConversationTrayRow,
  bucket: string,
  rowIndex: Map<string, TaskTrayRow>,
  todosById: Map<string, TodoWorkspaceItem>,
  sessionsByWireKey: Map<string, ResourceRow>,
  plans: Fields,
  itemsByWireKey: Map<string, Fields>,
  manager: string,
  group: string
): TaskTrayRow {
  const parts = parseWireKeyParts(wireRow.key);
  const indexed = rowIndex.get(wireRow.key);
  if (indexed) {
    return cloneTrayRowWithMeta(indexed, wireRow, bucket, parts.kind === 'task' ? todosById.get(parts.rawId) : undefined);
  }
  let row: TaskTrayRow;
  if (parts.kind === 'task') {
    const todo = todosById.get(parts.rawId);
    const data = todo ? todo.data() : Wire.payload(['id', 'manager'], [parts.rawId, manager]);
    const resource = ResourceRow.from(data, 'todo');
    resource.manager = manager;
    resource.group = group;
    const status = resolveServerBucketTodoStatus(bucket, '', todo);
    row = new TaskTrayRow('todo', parts.rawId, bucket, status, todo?.title || parts.rawId, todo?.notes || '', data, resource);
  } else if (parts.kind === 'agent') {
    const session = sessionsByWireKey.get(wireRow.key);
    const slash = parts.rawId.indexOf('/');
    const machine = slash >= 0 ? parts.rawId.slice(0, slash) : '';
    const sessionId = slash >= 0 ? parts.rawId.slice(slash + 1) : parts.rawId;
    const legacyId = machine ? pair(machine, sessionId) : parts.rawId;
    const data = session ? session.data() : Wire.payload(['id', 'machine_id', 'session_id'], [sessionId, machine, sessionId]);
    row = new TaskTrayRow('agent', legacyId, bucket, session?.state || 'working', session?.title || sessionId, '', data, session);
  } else if (parts.kind === 'plan') {
    const plan = Wire.record(plans[parts.rawId]);
    const first = Wire.rows(plan, 'tasks')[0] || {};
    row = new TaskTrayRow('plan', parts.rawId, bucket, 'plan', Wire.text(first, 'title') || parts.rawId, Wire.text(first, 'prompt'), plan);
  } else {
    const item = itemsByWireKey.get(wireRow.key) || {};
    const body = Wire.object(item, 'body');
    const rowKind = parts.kind === 'card' ? 'card' : 'message';
    row = new TaskTrayRow(rowKind, parts.rawId, bucket, rowKind, Wire.text(body, 'title') || parts.rawId, Wire.text(body, 'text'), item);
  }
  row.wireKey = wireRow.key;
  row.rootKey = wireRow.root || '';
  row.uncounted = wireRow.uncounted === true;
  row.fresh = wireRow.fresh === true;
  return row;
}

/**
 * Projects a conversation's tray using the hub's sorted `ConversationTray` when provided,
 * falling back gracefully per-entry (or wholly when absent / pre-tray hub) to `assistantTrayRows`.
 */
export function projectTrayWithServerEntries(
  serverTray: ConversationTray | undefined,
  directory: Fields[],
  sessions: ResourceRow[],
  items: Fields[],
  plans: Fields,
  requests: TrayRequest[],
  manager: string,
  group: string,
  conversation: string,
  main: string,
  now: number
): TraySnapshotProjection {
  const fallbackAll = assistantTrayRows(directory, sessions, items, plans, requests, manager, group, conversation, main, now);
  const rawNeedsRows = fallbackAll.filter((r: TaskTrayRow) => r.bucket === 'needs');
  const fallbackProgress = fallbackAll.filter((r: TaskTrayRow) => r.bucket === 'progress');
  const fallbackShelved = fallbackAll.filter((r: TaskTrayRow) => r.bucket === 'shelved');
  const fallbackDone = fallbackAll.filter((r: TaskTrayRow) => r.bucket === 'done');

  const rowIndex = new Map<string, TaskTrayRow>();
  for (const r of fallbackAll) {
    const wk = trayWireKeyForRow(r);
    r.wireKey = wk;
    if (!rowIndex.has(wk)) rowIndex.set(wk, r);
  }
  const todosById = new Map<string, TodoWorkspaceItem>();
  for (const raw of directory) {
    const id = Wire.text(raw, 'id').trim();
    if (id && Wire.text(raw, 'manager', manager) === manager) {
      todosById.set(id, new TodoWorkspaceItem(raw, manager));
    }
  }
  const sessionsByWireKey = new Map<string, ResourceRow>();
  for (const s of sessions) {
    if (s.manager === manager && (!s.group || s.group === group) && s.machine) {
      sessionsByWireKey.set('agent:' + s.machine + '/' + (s.session || s.id), s);
    }
  }
  const itemsByWireKey = new Map<string, Fields>();
  for (const item of items) {
    const id = Wire.text(item, 'id').trim();
    const kind = Wire.text(item, 'kind').trim();
    if (id) itemsByWireKey.set((kind === 'card' ? 'card:' : 'message:') + id, item);
  }

  const claimedServerKeys = new Set<string>();
  const entries = serverTray?.entries;
  const projectServerRows = (entry: ConversationTrayEntry, bucket: string): TrayEntryBucketResult => {
    const rows = (entry.rows || []).map((wr: ConversationTrayRow): TaskTrayRow => {
      claimedServerKeys.add(wr.key);
      return buildRowFromDirectoryIndex(wr, bucket, rowIndex, todosById, sessionsByWireKey, plans, itemsByWireKey, manager, group);
    });
    const shelved = (entry.shelved || []).map((wr: ConversationTrayRow): TaskTrayRow => {
      claimedServerKeys.add(wr.key);
      return buildRowFromDirectoryIndex(wr, 'shelved', rowIndex, todosById, sessionsByWireKey, plans, itemsByWireKey, manager, group);
    });
    return {
      n: entry.n,
      rows,
      shelved,
      more: entry.more && entry.more > 0 ? entry.more : 0,
      fromServer: true
    };
  };

  const fallbackEntryResult = (
    fallbackRows: TaskTrayRow[],
    fallbackShelvedRows: TaskTrayRow[] = []
  ): TrayEntryBucketResult => {
    const rows = fallbackRows.filter((r: TaskTrayRow) => !claimedServerKeys.has(r.wireKey || trayWireKeyForRow(r)));
    const shelved = fallbackShelvedRows.filter((r: TaskTrayRow) => !claimedServerKeys.has(r.wireKey || trayWireKeyForRow(r)));
    return {
      n: rows.length,
      rows,
      shelved,
      more: 0,
      fromServer: false
    };
  };

  const serverRunning = entries?.running ? projectServerRows(entries.running, 'progress') : undefined;
  const serverVerify = entries?.verify ? projectServerRows(entries.verify, 'verify') : undefined;
  const serverParked = entries?.parked ? projectServerRows(entries.parked, 'parked') : undefined;
  const serverReview = entries?.review ? projectServerRows(entries.review, 'review') : undefined;
  const serverFinished = entries?.finished ? projectServerRows(entries.finished, 'done') : undefined;

  const running = serverRunning || fallbackEntryResult(fallbackProgress, fallbackShelved);
  const verify = serverVerify || fallbackEntryResult([]);
  const parked = serverParked || fallbackEntryResult([]);
  const review = serverReview || fallbackEntryResult([]);
  const finished = serverFinished || fallbackEntryResult(fallbackDone);

  // Subtract every key claimed by server-sorted buckets so each task appears in at most one tray entry.
  const needsRows = rawNeedsRows.filter((r: TaskTrayRow) => !claimedServerKeys.has(r.wireKey || trayWireKeyForRow(r)));

  const serverCount = [running, verify, parked, review, finished].filter((e: TrayEntryBucketResult) => e.fromServer).length;
  const source: 'server' | 'partial' | 'fallback' = serverCount === 5 ? 'server' : serverCount > 0 ? 'partial' : 'fallback';
  const combined: TaskTrayRow[] = ([] as TaskTrayRow[])
    .concat(needsRows)
    .concat(running.rows)
    .concat(running.shelved)
    .concat(verify.rows)
    .concat(parked.rows)
    .concat(review.rows)
    .concat(finished.rows);
  const seenCombined = new Set<string>();
  const rows: TaskTrayRow[] = [];
  for (const r of combined) {
    const wk = r.wireKey || trayWireKeyForRow(r);
    if (seenCombined.has(wk)) continue;
    seenCombined.add(wk);
    rows.push(r);
  }

  return {
    source,
    epoch: serverTray?.epoch || '',
    rev: serverTray?.rev ?? -1,
    asOf: serverTray?.as_of ?? 0,
    needsRows,
    running,
    verify,
    parked,
    review,
    finished,
    rows
  };
}

/** Convenience wrapper returning combined `TaskTrayRow[]` with server sorting applied when present. */
export function assistantTrayRowsWithServer(
  serverTray: ConversationTray | undefined,
  directory: Fields[],
  sessions: ResourceRow[],
  items: Fields[],
  plans: Fields,
  requests: TrayRequest[],
  manager: string,
  group: string,
  conversation: string,
  main: string,
  now: number
): TaskTrayRow[] {
  return projectTrayWithServerEntries(
    serverTray, directory, sessions, items, plans, requests, manager, group, conversation, main, now
  ).rows;
}
