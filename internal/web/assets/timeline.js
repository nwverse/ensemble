// @ts-check
/** @typedef {{sessionKey:string, accountId:string, provider:string, title:string, canSend:boolean}} Thread */
/** @typedef {{sessionKey:string, createTimeMs:number, role:string, externalId:string, blocks:object[], local?:{status:string}}} Entry */
/** @typedef {{entries:Entry[], next:string}} Page */
/** @typedef {{page: (thread:Thread,cursor?:string)=>Promise<Page>, messages: (thread:Thread)=>Promise<Entry[]>, send:(thread:Thread,text:string,clientId:string,model?:string)=>Promise<unknown>}} TimelineAdapter */

/**
 * Standalone and companion share the space-scoped RPC contract.
 * @param {(method:string, params:object, headers?:object)=>Promise<any>} rpc
 * @returns {TimelineAdapter}
 */
function createTimelineAdapter(rpc) {
  return {
    // One page, oldest first; next asks for the one before it, '' at the start of the conversation.
    async page(thread, cursor = '') {
      const page = await rpc('agentsrc.messages', {session_key: thread.sessionKey, limit: 60, ...(cursor && {cursor})}, {'X-Ensemble-View': 'open'});
      if (page.session && (page.session.sessionKey !== thread.sessionKey || page.session.accountId !== thread.accountId)) {
        throw new Error('Unexpected conversation');
      }
      const entries = (page.messages || []).filter(/** @param {Entry} entry */ entry => entry.sessionKey === thread.sessionKey);
      return {entries, next: page.nextCursor || ''};
    },
    async messages(thread) {
      return (await this.page(thread)).entries;
    },
    async send(thread, text, clientId, model) {
      if (!thread.canSend) throw new Error('Read only');
      return rpc('agentsrc.send', {session_key: thread.sessionKey, client_id: clientId, text, model: model || undefined});
    }
  };
}

/** @param {TimelineAdapter} adapter @param {Thread[]} threads */
async function readTimeline(adapter, threads) {
  const pages = await Promise.all(threads.map(async thread => {
    const entries = await adapter.messages(thread);
    return entries.map(entry => ({...entry, thread}));
  }));
  const entries = pages.flat();
  return threads.length === 1 ? entries : entries.sort((a,b) => a.createTimeMs - b.createTimeMs);
}

/** @typedef {{account_id:string,session_key:string}} Destination */
/** @typedef {{group_id:string,name?:string,members:Destination[],task_ids:string[]}} Room */
/** @typedef {{group_id:string,task_id:string,recipient:Destination,text:string,status:string,expires_at:number,fingerprint:string,result?:string}} Proposal */

/** @param {(method:string,params:object)=>Promise<any>} rpc */
function createRoomAdapter(rpc) {
  /** @param {Thread} thread */
  const destination = thread => ({account_id:thread.accountId, session_key:thread.sessionKey});
  /** @param {Room} group @param {Thread[]} sessions */
  function resolve(group, sessions) {
    const threads = group.members.map(m => sessions.find(s => s.canSend &&
      s.accountId === m.account_id && s.sessionKey === m.session_key));
    if (threads.some(s => !s) || new Set(threads).size !== threads.length || threads.length < 2) return null;
    return {...group, threads: /** @type {Thread[]} */ (threads)};
  }
  return {
    /** @param {Thread[]} sessions */
    async list(sessions) {
      /** @type {Room[]} */
      const groups = await rpc('club.groups.list', {});
      return groups.map(group => resolve(group, sessions)).filter(Boolean).reverse();
    },
    /** @param {string} group_id @param {Thread[]} threads */
    async create(group_id, threads, name='') {
      const group = await rpc('club.groups.create', {group_id, name, members:threads.map(destination)});
      if (group.group_id !== group_id || group.members.length !== threads.length || !resolve(group, threads)) {
        throw Error('Unexpected group');
      }
      return group;
    },
    /** @param {Room} group @param {Thread} thread @param {string} text @param {string} task_id */
    async propose(group, thread, text, task_id) {
      return rpc('club.groups.propose', {group_id:group.group_id, task_id, recipient:destination(thread), text});
    },
    /** @param {Proposal} task @param {'approve'|'send'|'revoke'} action */
    async act(task, action) {
      const {group_id, task_id, fingerprint} = task;
      return rpc('club.groups.' + action, action === 'approve'
        ? {group_id, task_id, fingerprint} : {group_id, task_id});
    },
    /** @param {Room & {threads:Thread[]}} group */
    async entries(group) {
      const {group_id} = group;
      const entries = [];
      for (const task_id of group.task_ids) {
        /** @type {Proposal} */
        const task = await rpc('club.groups.status', {group_id, task_id});
        const thread = group.threads.find(s => s.accountId === task.recipient.account_id &&
          s.sessionKey === task.recipient.session_key);
        if (!thread || task.group_id !== group_id || task.task_id !== task_id) throw Error('Unexpected receipt');
        entries.push({role:'user', thread, task, blocks:[{type:'text',text:task.text}]});
        if (task.status === 'done' && task.result) entries.push({
          role:'assistant', thread, task, blocks:[{type:'text',text:task.result}]
        });
      }
      return entries;
    }
  };
}

/** @typedef {{data:{query:(name:string,params:object)=>Promise<any>},actions:{invoke:(name:string,params:object)=>Promise<{data:any}>}}} PersonaGuest */
/** @param {PersonaGuest} guest @param {string} method @param {object} params */
async function personaRPC(guest, method, params) {
  // The guest unwraps query data itself. Actions need a fresh, trusted click.
  switch (method) {
    case 'agentsrc.status': case 'agentsrc.sessions': case 'agentsrc.messages': case 'agentsrc.search':
    case 'club.cursor.receipt': case 'club.cursor.names': case 'club.cursor.prepare': case 'club.cursor.check':
    case 'club.groups.list': case 'club.groups.get': case 'club.groups.status':
      return guest.data.query(method, params);
    case 'club.cursor.add': case 'club.cursor.start':
    case 'agentsrc.send': case 'club.groups.create': case 'club.groups.propose':
    case 'club.groups.approve': case 'club.groups.send': case 'club.groups.revoke':
      return (await guest.actions.invoke(method, params)).data;
    default:
      throw Error('Unsupported host operation');
  }
}
