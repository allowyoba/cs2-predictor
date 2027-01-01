//go:build integration

package postgres_test

import (
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func BenchmarkVoteAuditHistory(b *testing.B) {
	for _, voters := range []int{1, 5, 40} {
		b.Run(fmt.Sprintf("voters_%d", voters), func(b *testing.B) { benchmarkVoteAudit(b, voters) })
	}
}

func auditHistory(b testing.TB, voters int) (func(), func()) {
	pool, ctx, _ := normalizationFixture(b)
	_, err := pool.Exec(ctx, fmt.Sprintf(`
 INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,first_score,second_score,actual_started_at)
 SELECT gen_random_uuid(),event_id,provider_id,i::text,'FINISHED',series_kind,3,2,0,now()-interval '1 hour'
 FROM esport_match CROSS JOIN generate_series(1,3100) i;
 INSERT INTO match_team(match_id,position,team_id)
 SELECT m.id,t.position,t.team_id FROM esport_match m CROSS JOIN match_team t WHERE m.status='FINISHED';
 INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,status,closes_at,bot_managed_deadline,first_team_id,second_team_id)
 SELECT gen_random_uuid(),-883,m.id,m.external_id,'CLOSED',now(),true,t1.team_id,t2.team_id
 FROM esport_match m JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 JOIN generate_series(1,918) n ON m.external_id=n::text
 WHERE m.status='FINISHED';
 INSERT INTO match_settlement(poll_id,result_hash,settled_at,exact_points)
 SELECT id,'done',now()-CASE WHEN telegram_poll_id::int<=70 THEN interval '1 minute' ELSE interval '40 days' END,2 FROM match_poll;
 INSERT INTO telegram_user(id,display_name) SELECT i,'Fixture' FROM generate_series(1,%[1]d) i;
 INSERT INTO poll_option(poll_id,option_index,first_score,second_score)
 SELECT id,i,a,b FROM match_poll CROSS JOIN (VALUES(0,2,0),(1,2,1),(2,1,2),(3,0,2)) o(i,a,b);
 INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)
 SELECT id,i,(i-1)%%4,now()-interval '2 hours' FROM match_poll CROSS JOIN generate_series(1,%[1]d) i WHERE i<=4 OR telegram_poll_id::int<=97;
 INSERT INTO prediction_vote_revision(poll_id,user_id,option_index,recorded_at)
 SELECT poll_id,user_id,option_index,voted_at FROM prediction_vote JOIN match_poll ON id=poll_id ORDER BY telegram_poll_id::int,user_id LIMIT greatest(538,70*%[1]d);
 INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)
 SELECT poll_id,user_id,CASE WHEN option_index=1 THEN 1 ELSE 2 END,CASE WHEN option_index=1 THEN 'OUTCOME' ELSE 'EXACT_SCORE' END,now()
 FROM prediction_vote WHERE option_index<2;
 ANALYZE match_poll,match_team,esport_match,match_settlement,prediction_vote,prediction_vote_revision,poll_option,score_award,early_telegram_vote,pending_match_settlement;`, voters))
	if err != nil {
		b.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	sample := func() {
		sampler.Sample(ctx)
		h, ok := sampler.DeliveryHealth()
		if !ok || h.Votes != 70*voters || h.MissingVotes != 0 || h.MismatchedVotes != 0 || h.AwardErrors != 0 {
			b.Fatalf("unexpected snapshot %+v", h)
		}
	}
	return sample, func() {
		families, err := reg.Gather()
		if err != nil {
			b.Fatal(err)
		}
		for _, f := range families {
			if f.GetName() == "bot_database_sampler_up" && f.Metric[0].GetGauge().GetValue() == 1 {
				return
			}
		}
		b.Fatal("state sampler failed")
	}
}

func benchmarkVoteAudit(b *testing.B, voters int) {
	sample, verify := auditHistory(b, voters)
	sample()
	b.ResetTimer()
	for range b.N {
		sample()
	}
	b.StopTimer()
	verify()
}

func TestVoteAuditHistory(t *testing.T) {
	sample, verify := auditHistory(t, 5)
	sample()
	verify()
}
