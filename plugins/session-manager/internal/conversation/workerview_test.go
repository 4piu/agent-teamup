package conversation

import (
 "bufio"
 "context"
 "database/sql"
 "encoding/json"
 "fmt"
 "os"
 "path/filepath"
 "strings"
 "testing"
 "github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
 _ "modernc.org/sqlite"
)

func TestRecordedActivity(t *testing.T) {
 for _, app := range []string{"claude", "codex", "copilot", "opencode"} {
  t.Run(app,func(t *testing.T){
   suffix:="-live.jsonl"; if app=="opencode" {suffix="-live.sse"}
   f,e:=os.Open("testdata/"+app+suffix); if e!=nil {t.Fatal(e)}; defer f.Close()
   observer:=ActivityObserver{App:app}; found:=map[string]bool{}
   scan:=bufio.NewScanner(f); scan.Buffer(nil,1<<20)
   for scan.Scan(){raw:=strings.TrimPrefix(scan.Text(),"data: "); if v,ok:=observer.Observe([]byte(raw));ok {found[v]=true}}
   if e:=scan.Err();e!=nil {t.Fatal(e)}
   shell, edit:=false,false
   for v:=range found {shell=shell||strings.HasPrefix(v,"Running ");edit=edit||strings.HasPrefix(v,"Editing ")}
   if !shell||!edit||!found["Writing"] {t.Fatalf("activities: %v",found)}
  })
 }
}

func TestRecordedHistory(t *testing.T){
 for _,app:=range []string{"claude","codex","copilot"}{t.Run(app,func(t *testing.T){
  page,e:=ReadJSONL(context.Background(),"testdata/"+app+"-history-0.jsonl",app,"sample",adapter.HistoryQuery{})
  if e!=nil {t.Fatal(e)}; kinds:=map[string]int{}; done:=0
  for _,i:=range page.Items {kinds[i.Kind]++;if i.Tool!=nil&&i.Tool.Status=="done" {done++}}
  if kinds["prompt"]==0||kinds["reply"]==0||done==0 {t.Fatalf("kinds=%v done=%d",kinds,done)}
 })}
}

func TestJSONLPages(t *testing.T){
 path:=filepath.Join(t.TempDir(),"history.jsonl");f,e:=os.Create(path);if e!=nil {t.Fatal(e)}
 for i:=0;i<100000;i++ {fmt.Fprintf(f,"{\"type\":\"user.message\",\"id\":\"%d\",\"data\":{\"content\":\"hi\"}}\n",i)}
 fmt.Fprint(f,"invalid\n{\"type\":\"user.message\",\"id\":\"partial\",\"data\":{\"content\":\"hi\"}}")
 f.Close();q:=adapter.HistoryQuery{};seen:=map[string]bool{};var newer string
 for {p,e:=ReadJSONL(context.Background(),path,"copilot","s",q);if e!=nil {t.Fatal(e)}
  if len(p.Items)>100 {t.Fatal("page bound")};if newer=="" {newer=p.Newer}
  for _,item:=range p.Items {if seen[item.ID] {t.Fatalf("duplicate %s",item.ID)};seen[item.ID]=true}
  if p.Older=="" {break};q.Before=p.Older
 }
 if len(seen)!=100000||seen["partial"] {t.Fatalf("items=%d partial=%v",len(seen),seen["partial"])}
 f,_=os.OpenFile(path,os.O_APPEND|os.O_WRONLY,0600);fmt.Fprint(f,"\n");f.Close()
 p,e:=ReadJSONL(context.Background(),path,"copilot","s",adapter.HistoryQuery{After:newer});if e!=nil||len(p.Items)!=1||p.Items[0].ID!="partial" {t.Fatalf("after: %+v %v",p,e)}
 cut:=TextItem("id","reply",strings.Repeat("é",5000));if len(cut.Text)>8192||cut.TextBytes!=10000 {t.Fatal("cut",cut)}
 p,e=ReadJSONL(context.Background(),path,"copilot","new",adapter.HistoryQuery{After:newer});if e!=nil||!p.Replaced {t.Fatal("replacement",p,e)}
 if _,e=ReadJSONL(context.Background(),path,"copilot","new",adapter.HistoryQuery{Before:newer});e==nil {t.Fatal("wrong-conversation before accepted")}
}

func TestOpenCodeMutableRow(t *testing.T){
 path:=filepath.Join(t.TempDir(),"opencode.db");db,e:=sql.Open("sqlite",path);if e!=nil {t.Fatal(e)};defer db.Close()
 _,e=db.Exec(`CREATE TABLE session_message(id TEXT,session_id TEXT,seq INTEGER,type TEXT,data TEXT); INSERT INTO session_message VALUES('m','s',5,'assistant','{"content":[{"type":"text","text":"before"}]}')`);if e!=nil {t.Fatal(e)}
 p,e:=ReadOpenCode(context.Background(),path,"s",adapter.HistoryQuery{});if e!=nil {t.Fatal(e)}
 if len(p.Items)!=1 {t.Fatal(p)};id:=p.Items[0].ID
 _,e=db.Exec(`UPDATE session_message SET data='{"content":[{"type":"text","text":"after"}]}'`);if e!=nil {t.Fatal(e)}
 p,e=ReadOpenCode(context.Background(),path,"s",adapter.HistoryQuery{After:p.Newer});if e!=nil||len(p.Items)!=1||p.Items[0].ID!=id||p.Items[0].Text!="after" {t.Fatalf("%+v %v",p,e)}
}

func TestOpenCodeRecordedRows(t *testing.T){
 raw,e:=os.ReadFile("testdata/opencode-stopped-session.json");if e!=nil {t.Fatal(e)}
 var source struct{Rows [][]json.RawMessage `json:"rows"`};if e=json.Unmarshal(raw,&source);e!=nil {t.Fatal(e)}
 count:=map[string]int{}
 for _,r:=range source.Rows {var id,kind,data string;json.Unmarshal(r[0],&id);json.Unmarshal(r[2],&kind);json.Unmarshal(r[5],&data)
  for _,i:=range ParseOpenCode(id,kind,[]byte(data)){count[i.Kind]++}}
 if count["prompt"]!=1||count["tool"]!=2||count["reply"]!=4 {t.Fatal(count)}
}
