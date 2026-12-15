/* First light. The same particles travel from the night sky into the live readout. */
(() => {
  const cover = document.querySelector('.cover');
  const studio = cover.querySelector('.studio');
  const text = document.getElementById('tokenReadout');
  const toggle = document.getElementById('flowToggle');
  const ink = document.getElementById('grains').getContext('2d');
  const mask = document.createElement('canvas').getContext('2d', {willReadFrequently:true});
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  const {sin, cos, PI, min, max} = Math;
  const sunrise = 3.55, finish = 6.5;
  let width, height, center, night, daytime, ridges;
  let lastAge = -1, frame, last, time = 0, age = 0, wait = 0, formed = 0;
  let value = '', typeKey = '', particles = [], pointer = null;
  let paused = reduced.matches, visible = true;
  if (!ink || !mask) return;
  cover.querySelector('.dawn-controls').hidden = false;
  function smooth(a,b,x) {
    const u = min(1,max(0,(x-a)/(b-a)));
    return u*u*(3-2*u);
  }
  // Rasterize only when the value or its layout changes. The source text
  // remains in the document for selection, assistive technology and fallback.
  function typeset() {
    const next = text.textContent;
    const rect = text.getBoundingClientRect();
    center = rect.top - cover.getBoundingClientRect().top + rect.height/2;
    const key = [next,width,height,center,rect.height,document.fonts.status].join(':');
    if (typeKey === key) return;
    typeKey = key;
    const face = '700 220px "Space Grotesk", sans-serif';
    mask.font = face;
    const bounds = mask.measureText(next);
    const w = mask.canvas.width = Math.ceil(bounds.width+12);
    const h = mask.canvas.height = 260;
    mask.font = face;
    mask.fillText(next,6,196);
    const pixels = mask.getImageData(0,0,w,h).data;
    const scale = min(width*(width < 650 ? .88 : .77)/w,rect.height*.96/220);
    const gap = max(1.06,min(4.4,4.25*scale), Math.sqrt(w*h*scale*scale/44000));
    const stride = gap/scale;
    const points = [];
    for (let y=0; y<h; y+=stride) {
      for (let x=0; x<w; x+=stride) {
        const u = x+Math.random()*stride*.72, v = y+Math.random()*stride*.72;
        if (u>=w || v>=h || pixels[(Math.floor(v)*w+Math.floor(u))*4+3]<118) continue;
        const angle = Math.random()*PI*2, spread = Math.random()**2*min(width*.23,300);
        points.push({x:(u-w/2)*scale+width/2, y:(v-122)*scale+center,
          r:gap*(.28+.28*Math.random()), phase:angle, dx:cos(angle)*spread, dy:sin(angle)*spread,
          sx:Math.random(), sy:Math.random(), shiftX:0, shiftY:0,
          delay:.91*u/w+.14*v/h+.24*Math.random()**2});
      }
    }
    if (value !== next) formed = 0;
    value = next;
    particles = next === '—' ? [] : points;
    studio.classList.toggle('painted',particles.length>0);
  }

  // Keep the faint galactic dust separate from the stars that actually fly.
  const stars = Array.from({length:1600}, () => ({
    x:Math.random(), y:Math.random(), phase:Math.random()*2*PI, size:.55+Math.random()**3*.95
  }));
  function backdrop() {
    const canvas = document.createElement('canvas');
    canvas.width = ink.canvas.width;
    canvas.height = ink.canvas.height;
    const ctx = canvas.getContext('2d');
    ctx.scale(canvas.width/width,canvas.height/height);
    return ctx;
  }
  function galaxy() {
    const ctx = backdrop();
    ctx.fillStyle = '#02050f';
    ctx.fillRect(0,0,width,height);
    const band = min(width,height)*.24;
    const axis = x => height*(.78-.57*x/width)+band*.08*sin(x/width*13);
    ctx.globalCompositeOperation = 'lighter';
    const clouds = Math.round(210*width/Math.hypot(width,height));
    for (let i=0;i<clouds;i++) {
      const x = Math.random()*width;
      const y = axis(x)+(Math.random()-.5)*band*1.4;
      const size = band*(.08+Math.random()**2*1.5);
      const cloud = ctx.createRadialGradient(x,y,0,x,y,size);
      cloud.addColorStop(0,i%3 ? '#21467c0d' : '#8248830a');
      cloud.addColorStop(1,'#28346900');
      ctx.fillStyle = cloud;
      ctx.fillRect(x-size,y-size,2*size,2*size);
    }
    ctx.globalCompositeOperation = 'source-over';
    ctx.fillStyle = '#b9dcff';
    const count = min(15000,width*height/88+1500);
    for (let i=0;i<count;i++) {
      const x = Math.random()*width;
      const y = i%3 ? axis(x)+(Math.random()-Math.random())*band : Math.random()*height;
      ctx.globalAlpha = .12+.58*Math.random();
      const d = .28+Math.random()*.59;
      ctx.fillRect(x,y,d,d);
    }
    return ctx.canvas;
  }
  // A single pass along the galaxy. In local coordinates the head is at zero
  // and the wake points back along the positive x axis.
  function meteor() {
    const t = (age-.25)/1.2;
    if (t<=0 || t>=1) return;
    const dx = width*.96, dy = height*.52;
    const distance = Math.hypot(dx,dy);
    const trail = distance*min(.42,t);
    const intensity = smooth(0,.14,t)*(1-smooth(.8,1,t));
    const size = min(1.35,max(.8,min(width,height)/600));
    ink.save();
    ink.translate(width*.99-dx*t,height*.19+dy*t);
    ink.rotate(Math.atan2(-dy,dx));
    ink.globalCompositeOperation = 'lighter';
    ink.globalAlpha = intensity;
    const streak = ink.createLinearGradient(0,0,trail,0);
    streak.addColorStop(0,'#fff9df');
    streak.addColorStop(.12,'#b8eaff');
    streak.addColorStop(.48,'#80bfff99');
    streak.addColorStop(1,'#888dff00');
    ink.fillStyle = streak;
    ink.beginPath();
    ink.moveTo(0,-1.55*size);
    ink.lineTo(trail,0);
    ink.lineTo(0,1.55*size);
    ink.fill();
    const halo = ink.createRadialGradient(0,0,0,0,0,32*size);
    halo.addColorStop(0,'#ffffff');
    halo.addColorStop(.09,'#fffce5');
    halo.addColorStop(.24,'#9cdeff9c');
    halo.addColorStop(1,'#537aff00');
    ink.fillStyle = halo;
    ink.fillRect(-48,-48,96,96);
    // Fixed emission times keep the sparks coherent at different frame rates.
    ink.fillStyle = '#d5efff';
    for (let i=0;i<240;i++) {
      const s = stars[i], elapsed = t-s.x;
      if (elapsed<0 || elapsed>.42) continue;
      ink.globalAlpha = intensity*(1-elapsed/.42)**2;
      const d = s.size*size*1.6;
      ink.fillRect(elapsed*distance*(.55+.4*s.y),sin(s.phase)*elapsed*68*size,d,d);
    }
    ink.restore();
  }
  function nightSky() {
    if (!night) night = galaxy();
    ink.drawImage(night,0,0,width,height);
    ink.fillStyle = '#d8e9ff';
    const count = min(stars.length,Math.round(width*height/800)+350);
    for (let i=0;i<count;i++) {
      const s = stars[i];
      const blink = (.5+.5*cos(s.phase+time*2.4))**4;
      const pass = (.99-s.x)/.96;
      const delay = age-(.25+1.2*pass);
      const along = max(0,1-Math.abs(s.y-.19-.52*pass)*9);
      const flash = along*max(0,1-Math.abs(delay-.1)*4);
      ink.globalAlpha = min(1,.28+.72*blink+flash);
      ink.fillRect(s.x*width,s.y*height,s.size+flash,s.size+flash);
    }
    ink.globalAlpha = 1;
  }

  // The same opaque ridges occlude the sun from first light to noon.
  function ridgelines() {
    return Array.from({length:6},(_,i) => {
      const path = new Path2D();
      path.moveTo(0,height);
      for (let x=0;x<=width;x++) {
        const u = x/width, t = u*13+i*11, edge = Math.abs(u*2-1);
        let y = .79+i*.043-(.1+i*.016)*edge;
        let noise = .025*sin(t)+.014*sin(2.8*t+i);
        for (let k=1;k<130;k*=2.15) noise += .006*sin(k*5.5*t+i)/k**.65;
        y += noise*(.35+.65*smooth(0,.5,edge));
        path.lineTo(x,height*y);
      }
      path.lineTo(width,height);
      path.closePath();
      return path;
    });
  }
  function mix(a,b,t) {
    const channel = n => Math.round(((a>>n)&255)*(1-t)+((b>>n)&255)*t);
    return 'rgb('+channel(16)+','+channel(8)+','+channel(0)+')';
  }
  const twilight = [0x865678,0x674e72,0x46416a,0x2c325b,0x192349,0x0b1632];
  const morning = [0xf1c9af,0xcebccc,0xa6acc9,0x818db4,0x516398,0x30487c];
  function landscape(ctx) {
    if (!ridges) ridges = ridgelines();
    const dawn = smooth(sunrise,4.65,age), day = smooth(4.67,finish,age);
    const rise = smooth(4.16,6.35,age);
    // Keep the first glimpse bright, then let the disc dissolve into low mist.
    const haze = smooth(5.62,finish,age);
    const x = width*.5, y = height*(.855-.142*rise);
    const radius = min(width*.056,height*.048);
    const sky = ctx.createLinearGradient(0,0,0,height);
    sky.addColorStop(0,mix(0x08152f,0xfafbff,day));
    sky.addColorStop(.37,mix(0x2e3865,0xfafbff,day));
    sky.addColorStop(.54,mix(0x75557d,0xfafbff,day));
    sky.addColorStop(.675,mix(0xee886c,0xfff8f2,day));
    sky.addColorStop(.78,mix(0xffc16e,0xffe5cf,day));
    sky.addColorStop(1,'#ffebda');
    ctx.fillStyle = sky;
    ctx.globalAlpha = dawn;
    ctx.fillRect(0,0,width,height);
    const glowSize = min(height*(.46-.17*day),width*.6);
    ctx.save();
    ctx.translate(x,y);
    ctx.scale(1,1-.7*haze);
    ctx.globalAlpha = dawn*(1-.78*haze);
    const glow = ctx.createRadialGradient(0,0,0,0,0,glowSize);
    glow.addColorStop(0,'#fffdcf');
    glow.addColorStop(.21,'#ffe195b3');
    glow.addColorStop(.6,'#ffb17338');
    glow.addColorStop(1,'#ffa47900');
    ctx.fillStyle = glow;
    ctx.fillRect(-glowSize,-glowSize,2*glowSize,2*glowSize);
    ctx.restore();
    if (dawn===1) {
      const disc = ctx.createRadialGradient(x,y,radius*(1-.65*haze),x,y,radius*(1.01+.35*haze));
      disc.addColorStop(0,'#fffff0');
      disc.addColorStop(1,'#fffff000');
      ctx.globalAlpha = 1-.72*haze;
      ctx.fillStyle = disc;
      ctx.fillRect(x-2*radius,y-2*radius,4*radius,4*radius);
      ctx.globalAlpha = 1;
    }
    const fog = mix(0xd59391,0xf5f7fc,day);
    ridges.forEach((path,i) => {
      const base = height*(.79+i*.043);
      const mist = ctx.createLinearGradient(0,base-height*.11,0,base+height*.036);
      const rock = mix(twilight[i],morning[i],day);
      mist.addColorStop(0,rock);
      mist.addColorStop(.59,rock);
      mist.addColorStop(1,fog);
      ctx.fillStyle = mist;
      ctx.fill(path);
    });
    // The last ridge dissolves into the page instead of a hard section edge.
    const mist = ctx.createLinearGradient(0,height*.89,0,height);
    mist.addColorStop(0,'#f5f7fc00');
    mist.addColorStop(1,'#f5f7fc');
    ctx.globalAlpha = day;
    ctx.fillStyle = mist;
    ctx.fillRect(0,height*.89,width,height*.11);
    ctx.globalAlpha = 1;
  }
  function sky() {
    if (age>=finish) {
      if (!daytime) {
        const ctx = backdrop();
        landscape(ctx);
        daytime = ctx.canvas;
        night = null;
      }
      ink.drawImage(daytime,0,0,width,height);
      return;
    }
    if (age<4.65) nightSky();
    if (age>sunrise) landscape(ink);
  }

  // The meteor leaves a diagonal wake. Stars settle out of that current in
  // reading order. Each grain keeps its own destination, even for a single 0.
  function drift(p,t,out) {
    const gather = smooth(.91+.57*(1-p.sx),1.86+.19*p.sy,t);
    const settle = smooth(1.63+p.delay,2.18+p.delay,t);
    const wind = gather*(1-settle);
    const u = (p.x/width-.5)*1.36+.5;
    const strand = p.sy-.5;
    const along = u+.28*(2.18-t)+.08*strand+.18*(p.sx-.5);
    const wave = sin(6.2*along-2.8*t+strand*1.9);
    const ripple = sin(12*along-3.5*t+p.phase*.09);
    const lift = (.45-along)*.38+.085*wave+.036*ripple;
    const thickness = .15*strand+.13*strand*strand*strand+.024*cos(p.phase);
    const free = (1-gather)*(1-settle);
    out.x = width*(p.sx*free+along*wind)+p.x*settle;
    out.y = height*p.sy*free+(center+min(height,width*.86)*(lift+thickness))*wind+p.y*settle;
    out.wind = wind;
    out.settle = settle;
  }

  // Bake the soft edge once. Only a fraction of the grains emit light.
  function bloom(color) {
    const ctx = document.createElement('canvas').getContext('2d');
    ctx.canvas.width = ctx.canvas.height = 64;
    const light = ctx.createRadialGradient(32,32,0,32,32,32);
    light.addColorStop(0,'#fff');
    light.addColorStop(.12,color+'a0');
    light.addColorStop(.46,color+'30');
    light.addColorStop(1,color+'00');
    ctx.fillStyle = light;
    ctx.fillRect(0,0,64,64);
    return ctx.canvas;
  }
  const glint = bloom('#8acbff');
  function convergence() {
    const head = {}, tail = {};
    const size = min(1.3,max(.64,min(width,height)/680));
    const trails = new Path2D();
    ink.save();
    ink.beginPath();
    let i = 0;
    for (const p of particles) {
      drift(p,age,head);
      const {x,y,wind,settle} = head;
      const blink = (.5+.5*cos(p.phase*6+time*3.1))**4;
      const catchLight = max(0,1-Math.abs(age-2.14-p.delay)/.19);
      const r = (.21+.34*blink)*(1-settle)+wind*.41+p.r*settle;
      ink.moveTo(x+r,y);
      ink.arc(x,y,r,0,2*PI);
      i++;
      if (i%5===0 && wind>.01) {
        drift(p,age-.035,tail);
        trails.moveTo(x,y);
        trails.lineTo(tail.x,tail.y);
      }
      if (i%7===0 && (wind>0 || catchLight>0)) {
        const d = size*(wind*14+catchLight*24);
        ink.globalAlpha = .32*wind+.5*catchLight;
        ink.drawImage(glint,x-d/2,y-d/2,d,d);
      }
    }
    ink.globalAlpha = .35;
    ink.lineWidth = .65*size;
    ink.strokeStyle = '#b8dfff';
    ink.stroke(trails);
    ink.globalAlpha = .66+.34*smooth(1.1,2.12,age);
    ink.fillStyle = '#f6f9ff';
    ink.fill();
    ink.restore();
  }

  function drawGrains() {
    if (!particles.length) return;
    if (age<3.6) return convergence();
    const radius = min(90,width*.12);
    const disperse = (1-formed)**3;
    if (age<5) ink.fillStyle = '#f6f9ff';
    else if (age<5.64) {
      // The lettering keeps its position. Invert the grains from bottom to top
      // as the warm sky behind them brightens, not all at once through grey.
      const edge = center+height*(.2-.4*smooth(5,5.58,age));
      const light = ink.createLinearGradient(0,edge-height*.014,0,edge+height*.014);
      light.addColorStop(0,'#eff7ff');
      light.addColorStop(1,'#152242');
      ink.fillStyle = light;
    } else ink.fillStyle = '#152242';
    ink.beginPath();
    for (const p of particles) {
      let x = p.x+p.dx*disperse, y = p.y+p.dy*disperse, r = p.r;
      if (!paused && age>=finish) {
        x += sin(time*1.5+p.phase)*r*.4;
        y += cos(time*1.7+p.phase)*r*.4;
        const dx = pointer ? x-pointer.x : 0, dy = pointer ? y-pointer.y : 0;
        const force = pointer ? max(0,1-(dx*dx+dy*dy)/(radius*radius))**3 : 0;
        p.shiftX += ((dx*.85+p.dx*.16)*force-p.shiftX)*.21;
        p.shiftY += ((dy*.85+p.dy*.16)*force-p.shiftY)*.21;
        x += p.shiftX;
        y += p.shiftY;
      }
      ink.moveTo(x+r,y);
      ink.arc(x,y,r,0,2*PI);
    }
    ink.fill();
  }

  function paint() {
    const reveal = smooth(5.65,finish,age);
    sky();
    drawGrains();
    meteor();
    if (lastAge<finish || age<finish) {
      if (lastAge<0 || age>=5.65 || age<lastAge) cover.style.setProperty('--reveal',reveal);
      cover.classList.toggle('starlit',age<5.64);
      cover.classList.toggle('opening',age<finish);
      const label = paused ? '开启动效' : age<finish ? '跳过开场' : '暂停动效';
      if (toggle.textContent!==label) toggle.textContent = label;
      lastAge = age;
    }
  }
  function tick(now) {
    if (now-last >= (age<finish ? 16 : 32)) {
      const dt = min(.1,(now-last)/1000);
      last = now;
      time += dt;
      // A slow request gets a bounded grace period, never a fabricated number.
      if (!particles.length && age>=1.45 && age<1.55 && wait<1.4) wait += dt;
      else age += dt;
      formed = min(1,formed+dt*.86);
      paint();
    }
    frame = requestAnimationFrame(tick);
  }
  function sync() {
    cancelAnimationFrame(frame);
    if (!visible || document.hidden) return;
    width = cover.clientWidth;
    height = cover.clientHeight;
    if (!width || !height) return;
    typeset();
    const ratio = min(2,devicePixelRatio,Math.sqrt(4000000/(width*height)));
    const w = Math.round(width*ratio), h = Math.round(height*ratio);
    if (ink.canvas.width!==w || ink.canvas.height!==h) {
      ink.canvas.width = w;
      ink.canvas.height = h;
      night = daytime = ridges = null;
    }
    ink.setTransform(ratio,0,0,ratio,0,0);
    if (paused) formed = 1;
    paint();
    last = performance.now();
    if (!paused) frame = requestAnimationFrame(tick);
  }
  function setPaused(state) {
    paused = state;
    pointer = null;
    if (paused) age = finish;
    lastAge = -1;
    toggle.setAttribute('aria-pressed',String(!paused));
    sync();
  }
  cover.addEventListener('pointermove',e => {
    if (paused || age<finish) return;
    const rect = cover.getBoundingClientRect();
    pointer = {x:e.clientX-rect.left,y:e.clientY-rect.top};
  });
  for (const event of ['pointerleave','pointercancel','pointerup']) {
    cover.addEventListener(event,() => pointer = null);
  }
  toggle.addEventListener('click',() => {
    if (age<finish) { age = finish; formed = 1; sync(); }
    else setPaused(!paused);
  });
  document.getElementById('replayDawn').addEventListener('click',() => {
    age = wait = 0;
    pointer = null;
    setPaused(false);
  });
  reduced.addEventListener('change',e => setPaused(e.matches));
  document.addEventListener('visibilitychange',sync);
  new MutationObserver(sync).observe(text,{childList:true});
  new ResizeObserver(sync).observe(cover);
  new IntersectionObserver(([entry]) => { visible = entry.isIntersecting; sync(); }).observe(cover);
  document.fonts.ready.then(() => { typeKey = ''; sync(); });
  setPaused(paused);
})();
