These synthetic media samples were generated with FFmpeg. The video has keyframes
every second and metadata at the front. An unused gap between chunks keeps the
middle outside Chromium's startup buffer, so a seek issues a separate request.
Gzip keeps the stored fixture small.

```sh
ffmpeg -f lavfi -i testsrc2=size=160x90:rate=12 -f lavfi -i sine=frequency=440:sample_rate=22050 -t 24 -c:v libx264 -threads 1 -pix_fmt yuv420p -g 12 -crf 24 -c:a aac -b:a 24k -movflags +faststart -map_metadata -1 /tmp/unpadded-pattern.mp4
python3 make-seek-fixture.py /tmp/unpadded-pattern.mp4 pattern.mp4.gz
ffmpeg -f lavfi -i sine=frequency=440:sample_rate=22050 -t 5 -c:a libmp3lame -b:a 32k -map_metadata -1 tone.mp3
```
