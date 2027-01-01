// Generate a reviewable privileged page and its web_bundle manifest fragment.
// No installed extension, grants, credentials or production manifest are changed.
const fs = require('node:fs');
const path = require('node:path');
const {createHash} = require('node:crypto');

function snapshot() {
  const source = name => fs.readFileSync(path.join(__dirname,'../assets',name),'utf8');
  let sheets;
  // Persona shows its own loading state: drop the start screen and put the style sheets back in the head.
  const links = /(?:  <link rel="stylesheet" [^\n]*\n)+/;
  const entry = source('index.html')
    .replace(/  <!-- boot:[^]*<!-- \/boot -->\n/, boot => { sheets = boot.match(links)[0].replaceAll(' media="print"',''); return ''; })
    .replace('</head>', () => sheets + '</head>')
    .replace(/  <script src="assets\/(standalone|desktop)\.js"><\/script>\n/g,'')
    .replace(/  <script src="assets\/(timeline|cursor|app).js"><\/script>\n/g,'')
    .replace('</body>','  <script type="module" src="assets/inbox.js"></script>\n</body>');
  // All three scripts share one lexical scope. The host installs its own guest.
  const files = new Map([
    ['assets/desktop.css',source('desktop.css')],
    ['assets/inbox.css',source('inbox.css')],
    ['assets/inbox.js',['timeline.js','cursor.js','app.js'].map(source).join('\n;\n')],
    ['assets/styles.css',source('styles.css')],
    ['index.html',entry]
  ]);
  const actions = ['agentsrc.send','club.groups.create','club.groups.propose',
    'club.groups.approve','club.groups.revoke','club.groups.send','club.cursor.add','club.cursor.start'];
  const queries = ['agentsrc.status','agentsrc.sessions','agentsrc.messages','agentsrc.search',
    'club.groups.list','club.groups.get','club.groups.status','club.cursor.prepare','club.cursor.receipt','club.cursor.names','club.cursor.check'];
  const manifest = {
    tier:'privileged',entry:'index.html',
    files:[...files].map(([path,body])=>({path,bytes:Buffer.byteLength(body),sha256:createHash('sha256').update(body).digest('hex')})),
    allowed_actions:actions,allowed_queries:queries,
    action_metadata:Object.fromEntries(actions.map(name=>[name,{confirm:true}]))
  };
  return {files,manifest};
}

module.exports = snapshot;
if (require.main===module) {
  const dest = process.argv[2];
  if (!dest) throw Error('Provide a new staging directory');
  const packaging = process.argv[3] === '--package';
  if (!packaging) fs.mkdirSync(dest);
  const page=path.join(dest,'web/privileged/ensemble-inbox');
  fs.mkdirSync(path.join(page,'assets'),{recursive:true});
  const {files,manifest}=snapshot();
  for (const [file,body] of files) fs.writeFileSync(path.join(page,file),body,{flag:'wx'});
  if (packaging) {
    const spec = JSON.parse(fs.readFileSync(path.join(dest,'persona-extension.json'),'utf8'));
    const ui = spec.contributes.ui;
    if (ui.some(item=>item.id==='ensemble-inbox')) throw Error('Duplicate inbox');
    ui.push({id:'ensemble-inbox',placement:'nav_page',title:'Ensemble',fallback_ui:'home',web_bundle:manifest});
    for (const file of ['persona-extension.json','persona-plugin.json']) {
      fs.writeFileSync(path.join(dest,file),JSON.stringify(spec,null,2)+'\n');
    }
  } else fs.writeFileSync(path.join(dest,'web_bundle.json'),JSON.stringify(manifest,null,2)+'\n',{flag:'wx'});
}
