// Run with node --test tests/library.test.cjs
const { test } = require('node:test')
const assert = require('node:assert/strict')
const vm = require('node:vm')
const fs = require('node:fs')
const path = require('node:path')

test('library isolates origins, excludes credentials and rejects stale writes', async () => {
  const store = {}
  let listener
  const chrome = {
    runtime: {
      getURL: n => 'chrome-extension://example/' + n,
      onMessage: { addListener: fn => { listener = fn } }
    },
    storage: { local: {
      setAccessLevel: async level => assert.equal(level.accessLevel, 'TRUSTED_CONTEXTS'),
      get: async () => structuredClone(store),
      set: async value => Object.assign(store, structuredClone(value)),
      remove: async k => delete store[k]
    } }
  }
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../extract/library.js'), 'utf8'), { chrome, URL })
  const popup = { url:chrome.runtime.getURL('popup.html') }
  const origin = 'https://reader.example'
  const tab = { tab:{ id:1 }, frameId:0, origin }
  const send = (sender,op,args={}) => new Promise(resolve => {
    listener({ type:'MT_LIBRARY', origin, op, ...args }, sender, resolve)
  })
  const data = { mtV2Library:'[1]', manga_keys_v1:'private', manga_sid:'private', manga_autotranslate_form_v2:'private' }
  assert.equal(await send(tab,'read'), null)
  assert.equal(await send(tab,'save',{ data }), null)
  assert.equal((await send(popup,'save',{ data })).rev, 1)
  assert.equal((await send(tab,'read')).data.mtV2Library,'[1]')
  assert.equal(await send({ ...tab,origin:'https://other.example' },'read'),null)
  assert.equal(await send({ ...tab,frameId:2 },'read'),null)
  assert.equal(await send(tab,'forget'),null)
  assert.equal((await send(tab,'update',{ rev:1,data:{ mtV2Library:'[]' } })).rev,2)
  assert.equal((await send(tab,'update',{ rev:1,data })).stale,true)
  assert.equal((await send(tab,'read')).data.mtV2Library,'[]')
  assert.equal(JSON.stringify(store).includes('private'),false)
  await send(popup,'unlink')
  assert.equal(await send(tab,'read'),null)
  assert.equal((await send(tab, 'offer')).linked, false)
  assert.equal((await send(tab, 'offer')).data, undefined)
  assert.equal(await send(tab, 'restoreOnce', {rev:1}), null)
  assert.equal(await send({...tab,frameId:2}, 'restoreOnce',{rev:2}), null)
  assert.equal((await send(tab, 'restoreOnce', {rev:2})).data.mtV2Library, '[]')
  assert.equal(await send(tab,'read'),null)
  assert.equal((await send(popup,'load',{ origin:'https://new.example' })).data.mtV2Library,'[]')
  await send(popup,'forget')
  assert.equal(Object.keys(store).length,0)
})

test('idle extension asks before restoring, including on an unlinked translator', async () => {
  const script=fs.readFileSync(path.join(__dirname, '../extract/library-page.js'),'utf8')
  for(const allow of [false,true]) {
    const calls=[], store=new Map(), origin='https://reader.example'
    const storage={getItem:k=>store.get(k),setItem:(k,v)=>store.set(k,v),removeItem:k=>store.delete(k)}
    const context={
      self:1,top:1,isSecureContext:true, navigator:{language:'fa'},
      MutationObserver:class {observe(){} disconnect(){}},
      document:{getElementById:()=>true},localStorage:storage,sessionStorage:storage,
      location:{origin,reload:()=>calls.push('reload')},
      confirm:question=>{assert.ok(question.includes(origin));calls.push('confirm');return allow},
      chrome:{runtime:{sendMessage:async msg=>{
        calls.push(msg.op)
        return msg.op==='offer'?{exists:true,linked:false,rev:1}:
          {rev:1,fields:['mtV2Library'],data:{mtV2Library:'[4]',manga_keys_v1:'secret'}}
      }}}
    }
    vm.runInNewContext(script,context)
    await new Promise(resolve=>setImmediate(resolve))
    assert.deepEqual(calls,allow?['offer','confirm','restoreOnce','reload']:['offer','confirm'])
    assert.equal(store.has('manga_keys_v1'),false)
    assert.equal(store.get('mtV2Library'),allow?'[4]':undefined)
    if(allow){
      vm.runInNewContext(script,context)
      await new Promise(resolve=>setImmediate(resolve))
      assert.equal(calls.filter(x=>x==='confirm').length,1)
    }
  }
})
