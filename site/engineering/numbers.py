from datetime import datetime, timedelta
# running example: Larkspur
slots, workers, lease = 16, 2, 30
print("capacity slots", slots*workers)
print("heartbeat interval", lease/3)
# backoff: u * min(cap, base*2^(attempt-1)), base 1s cap 3600
for a in range(1,6): print("attempt",a,"ceiling",min(3600,1*2**(a-1)),"u=0.5 ->",0.5*min(3600,1*2**(a-1)))
print("attempt where cap binds:", next(a for a in range(1,40) if 2**(a-1)>=3600))
# materializer example: interval 10 min, next_fire_at 02:00, now 02:47:30
nf=datetime(2026,12,12,2,0); now=datetime(2026,12,12,2,47,30); iv=timedelta(minutes=10)
n=(now-nf)//iv+1; last=nf+(n-1)*iv
print("n",n,"last",last.time(),"next",(last+iv).time(), "slots",[ (nf+k*iv).time().strftime('%H:%M') for k in range(n)])
# catch-up with max 3
print("catch_up max3", [(nf+k*iv).time().strftime('%H:%M') for k in range(max(0,n-3),n)])
# E-derived ratios
print("E2 b10/b1", 3003/1750)
print("E3 rpc ratio", 373/4, "cpu ratio", 22.6/2.0)
print("E7 compl/nominal", 1023/1600, "growth check", 3200-1023)
print("E9 per idle", (1055.8-6.5)/256, (268.6-6.5)/64, (71.8-6.5)/16)
print("E10 cost", 1-39733/45527)
print("E5 drop 1->4", 1-2165/2764, "1->2", 1-2370/2764)
print("E1 1->16", 2790/1796)
print("E4 recovery - lease", [4.1-5,14.1-15,29.6-30,59.3-60])
# heartbeat: 32 running jobs, per job vs batch per lease
print("per-job hb rps for 32 jobs", 32/(lease/3), "batched", workers/(lease/3))
# heartbeat chunk count for 2500 jobs
import math; print("chunks for 2500", math.ceil(2500/1000))
# release cap example: cap 10
# EXPLAIN: 14 of 256 buffers
print("pick share", 14/256)
# idle statements per worker theoretical: 4 ticks/s
print("ticks/s", 1/0.25)
# WAL
print("WAL diff", 914-855)
# load test
print("F2 total", 5997+1)
