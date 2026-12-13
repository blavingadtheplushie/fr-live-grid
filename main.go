package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"
)

const (
	odsHost    = "https://odre.opendatasoft.com"
	dataset    = "eco2mix-national-tr"
	port       = "8080"
	fetchEvery = 15 * time.Minute
)

type odsRecord struct {
	Fields struct {
		DateHeure    string   `json:"date_heure"`
		Consommation *float64 `json:"consommation"`
		PrevisionJ   *float64 `json:"prevision_j"`
		PrevisionJ1  *float64 `json:"prevision_j1"`
		Nucleaire    *float64 `json:"nucleaire"`
		Eolien       *float64 `json:"eolien"`
		Solaire      *float64 `json:"solaire"`
		Hydraulique  *float64 `json:"hydraulique"`
		Gaz          *float64 `json:"gaz"`
		Charbon      *float64 `json:"charbon"`
		Fioul        *float64 `json:"fioul"`
		Bioenergies  *float64 `json:"bioenergies"`
		TauxCO2      *float64 `json:"taux_co2"`
	} `json:"fields"`
}

type odsResponse struct {
	NHits   int         `json:"nhits"`
	Records []odsRecord `json:"records"`
}

type point struct {
	T            time.Time `json:"t"`
	Consommation float64   `json:"consommation"`
	Production   float64   `json:"production"`
	Nucleaire    float64   `json:"nucleaire"`
	Eolien       float64   `json:"eolien"`
	Solaire      float64   `json:"solaire"`
	Hydraulique  float64   `json:"hydraulique"`
	Gaz          float64   `json:"gaz"`
	Charbon      float64   `json:"charbon"`
	Fioul        float64   `json:"fioul"`
	Bioenergies  float64   `json:"bioenergies"`
	TauxCO2      float64   `json:"taux_co2"`
}

type snapshot struct {
	GeneratedAt time.Time `json:"generated_at"`
	Latest      point     `json:"latest"`
	Series      []point   `json:"series"`
}

var (
	mu      sync.Mutex
	current snapshot
)

func val(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

var (
	parisOnce sync.Once
	paris     *time.Location
)

func parisLoc() *time.Location {
	parisOnce.Do(func() {
		var err error
		paris, err = time.LoadLocation("Europe/Paris")
		if err != nil {
			paris = time.FixedZone("CET", 3600)
		}
	})
	return paris
}

func fetchDay(day string) ([]point, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", odsHost+"/api/records/1.0/search/", nil)
	q := req.URL.Query()
	q.Set("dataset", dataset)
	q.Set("rows", "100")
	q.Set("timezone", "Europe/Paris")
	q.Set("refine.date", day)
	req.URL.RawQuery = q.Encode()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ods status %d", resp.StatusCode)
	}
	var r odsResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	var pts []point
	for _, rec := range r.Records {
		f := rec.Fields
		t, err := time.Parse(time.RFC3339, f.DateHeure)
		if err != nil {
			continue
		}
		p := point{T: t}
		p.Consommation = val(f.Consommation)
		p.Nucleaire = val(f.Nucleaire)
		p.Eolien = val(f.Eolien)
		p.Solaire = val(f.Solaire)
		p.Hydraulique = val(f.Hydraulique)
		p.Gaz = val(f.Gaz)
		p.Charbon = val(f.Charbon)
		p.Fioul = val(f.Fioul)
		p.Bioenergies = val(f.Bioenergies)
		p.TauxCO2 = val(f.TauxCO2)
		p.Production = p.Nucleaire + p.Eolien + p.Solaire + p.Hydraulique + p.Gaz + p.Charbon + p.Fioul + p.Bioenergies
		if p.Consommation == 0 && p.Production == 0 {
			continue // créneaux pas encore publiés
		}
		pts = append(pts, p)
	}
	return pts, nil
}

func fetch() error {
	now := time.Now().In(parisLoc())
	today := now
	y, err1 := fetchDay(today.AddDate(0, 0, -1).Format("2006-01-02"))
	t, err2 := fetchDay(today.Format("2006-01-02"))
	if err1 != nil && err2 != nil {
		return fmt.Errorf("both days failed: %v / %v", err1, err2)
	}
	pts := append(y, t...)
	if len(pts) == 0 {
		return fmt.Errorf("no data")
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].T.Before(pts[j].T) })
	// garde les dernières 48 h
	cutoff := now.Add(-48 * time.Hour)
	kept := pts[:0]
	for _, p := range pts {
		if p.T.After(cutoff) {
			kept = append(kept, p)
		}
	}
	pts = kept
	if len(pts) == 0 {
		return fmt.Errorf("no data in window")
	}
	mu.Lock()
	current = snapshot{GeneratedAt: time.Now(), Latest: pts[len(pts)-1], Series: pts}
	mu.Unlock()
	return nil
}

func refresher() {
	for {
		if err := fetch(); err != nil {
			fmt.Fprintln(os.Stderr, "fetch:", err)
		}
		time.Sleep(fetchEvery)
	}
}

var indexTmpl = template.Must(template.New("index").Parse(indexHTML))

func main() {
	if err := fetch(); err != nil {
		fmt.Fprintln(os.Stderr, "initial fetch:", err)
	}
	go refresher()
	http.HandleFunc("/api/now", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := current
		mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s)
	})
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		indexTmpl.Execute(w, nil)
	})
	fmt.Println("listening on :" + port)
	http.ListenAndServe(":"+port, nil)
}

const indexHTML = `<!doctype html>
<html lang="fr">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>France électrique — temps réel</title>
<style>
:root{--bg:#0b1020;--panel:#121a30;--ink:#e8ecf6;--dim:#8b95b3;--acc:#ffd166;--line:#232c4a}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--ink);font:15px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
.wrap{max-width:960px;margin:0 auto;padding:28px 20px 60px}
h1{font-size:22px;margin:0 0 4px}
.sub{color:var(--dim);font-size:13px;margin-bottom:22px}
.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin-bottom:26px}
.card{background:var(--panel);border:1px solid var(--line);border-radius:14px;padding:14px 16px}
.card .k{font-size:12px;color:var(--dim);letter-spacing:.04em;text-transform:uppercase}
.card .v{font-size:26px;font-weight:700;margin-top:4px;font-variant-numeric:tabular-nums}
.card .u{font-size:13px;color:var(--dim);font-weight:400;margin-left:3px}
h2{font-size:15px;margin:26px 0 10px;color:var(--dim);font-weight:600}
#chart{width:100%;height:260px;display:block}
.mix{display:flex;flex-direction:column;gap:10px}
.mrow{display:grid;grid-template-columns:96px 1fr 150px;align-items:center;gap:12px}
.mrow .lab{color:var(--dim);font-size:13px}
.mrow .track{height:14px;border-radius:7px;background:var(--line);overflow:hidden}
.mrow .track i{display:block;height:100%;border-radius:7px}
.mrow .n{font-variant-numeric:tabular-nums;text-align:right;font-size:13px}
.mrow .n b{font-weight:600}
.mrow .n span{color:var(--dim)}
@media (max-width:520px){.mrow{grid-template-columns:78px 1fr 110px;font-size:12px}}
footer{margin-top:34px;color:var(--dim);font-size:12px;line-height:1.6}
footer a{color:var(--acc)}
@media (max-width:520px){.card .v{font-size:22px}}
</style>
</head>
<body>
<div class="wrap">
<h1>France électrique ⚡ temps réel</h1>
<p class="sub">consommation et production électrique de la France, actualisées toutes les 15 minutes — données RTE éCO₂mix via l'API open data (odre.opendatasoft.com)</p>
<div class="grid" id="cards"></div>
<h2>consommation — 24 dernières heures</h2>
<canvas id="chart" width="920" height="260"></canvas>
<h2>mix électrique actuel</h2>
<div class="mix" id="mix"></div>
<footer>données : <a href="https://www.data.gouv.fr/fr/datasets/eco2mix-temps-reel/" target="_blank" rel="noopener">RTE éCO₂mix temps réel</a> — Licence Ouverte v2.0 (Etalab) — source API : odre.opendatasoft.com — <span id="upd"></span></footer>
</div>
<script>
const SOURCES=[
 {k:'nucleaire',n:'nucléaire',c:'#8ab4f8'},
 {k:'eolien',n:'éolien',c:'#93c5fd'},
 {k:'solaire',n:'solaire',c:'#ffd166'},
 {k:'hydraulique',n:'hydraulique',c:'#60a5fa'},
 {k:'gaz',n:'gaz',c:'#f87171'},
 {k:'charbon',n:'charbon',c:'#9ca3af'},
 {k:'fioul',n:'fioul',c:'#fbbf24'},
 {k:'bioenergies',n:'bioénergies',c:'#86efac'},
];
const fmt=v=>Math.round(v).toLocaleString('fr-FR');
async function load(){
 const r=await fetch('/api/now'); const d=await r.json();
 const L=d.latest;
 const cards=[
  ['consommation',fmt(L.consommation),'MW'],
  ['production',fmt(L.production),'MW'],
  ['nucléaire',fmt(L.nucleaire),'MW'],
  ['éolien + solaire',fmt(L.eolien+L.solaire),'MW'],
  ['taux CO₂',Math.round(L.taux_co2),'g/kWh'],
 ];
 document.getElementById('cards').innerHTML=cards.map(c=>'<div class="card"><div class="k">'+c[0]+'</div><div class="v">'+c[1]+'<span class="u">'+c[2]+'</span></div></div>').join('');
 const mix=document.getElementById('mix');
 const total=SOURCES.reduce((a,s)=>a+(L[s.k]||0),0)||1;
 const maxv=Math.max(...SOURCES.map(s=>L[s.k]||0))||1;
 mix.innerHTML=SOURCES.map(s=>{
  const v=L[s.k]||0, pct=v/total*100;
  return '<div class="mrow"><span class="lab">'+s.n+'</span><span class="track"><i style="width:'+(v/maxv*100)+'%;background:'+s.c+'"></i></span><span class="n"><b>'+fmt(v)+' MW</b> <span>· '+pct.toFixed(1)+' %</span></span></div>';
 }).join('');
 draw(d.series);
 document.getElementById('upd').textContent='dernière donnée : '+new Date(L.t).toLocaleTimeString('fr-FR')+' · page mise à jour à '+new Date(d.generated_at).toLocaleTimeString('fr-FR');
}
function draw(series){
 const cv=document.getElementById('chart'), ctx=cv.getContext('2d');
 const dpr=window.devicePixelRatio||1;
 cv.width=cv.clientWidth*dpr; cv.height=260*dpr; ctx.scale(dpr,dpr);
 const W=cv.clientWidth, H=260, padL=52, padR=12, padT=14, padB=26;
 ctx.clearRect(0,0,W,H);
 const ys=series.map(p=>p.consommation);
 const max=Math.max(...ys)*1.08, min=Math.min(...ys)*0.92;
 const x=i=>padL+(W-padL-padR)*i/(series.length-1);
 const y=v=>padT+(H-padT-padB)*(1-(v-min)/(max-min));
 // grid
 ctx.strokeStyle='#232c4a'; ctx.lineWidth=1;
 for(let g=0;g<=4;g++){
  const v=min+(max-min)*g/4, yy=y(v);
  ctx.beginPath(); ctx.moveTo(padL,yy); ctx.lineTo(W-padR,yy); ctx.stroke();
  ctx.fillStyle='#8b95b3'; ctx.font='11px system-ui'; ctx.textAlign='right';
  ctx.fillText(Math.round(v/1000)+' GW',padL-8,yy+4);
 }
 // area + line
 ctx.beginPath();
 series.forEach((p,i)=>{ i?ctx.lineTo(x(i),y(p.consommation)):ctx.moveTo(x(i),y(p.consommation)); });
 ctx.strokeStyle='#ffd166'; ctx.lineWidth=2; ctx.stroke();
 ctx.lineTo(x(series.length-1),H-padB); ctx.lineTo(x(0),H-padB); ctx.closePath();
 ctx.fillStyle='rgba(255,209,102,.12)'; ctx.fill();
 // x labels
 ctx.fillStyle='#8b95b3'; ctx.textAlign='center';
 const step=Math.ceil(series.length/6);
 series.forEach((p,i)=>{ if(i%step===0){ ctx.fillText(new Date(p.t).toLocaleTimeString('fr-FR',{hour:'2-digit',minute:'2-digit'}),x(i),H-8); } });
}
load();
setInterval(load, 60*1000);
</script>
</body>
</html>`
