Create wallet:

```bash
mkdir -p ./testnet_workspace/{node-a,node-b,wallets,rpc}
printf '%s' '12345' > ./testnet_workspace/wallets/a.pass
printf '%s' '123456' > ./testnet_workspace/wallets/b.pass
chmod 600 ./testnet_workspace/wallets/*.pass

./galbend-testnet \
  --data-dir ./testnet_workspace/node-a \
  --wallet --wallet-action create \
  --wallet-file ./testnet_workspace/wallets/wallet-a.wallet \
  --wallet-password-file ./testnet_workspace/wallets/a.pass \
  --wallet-recovery-file ./testnet_workspace/wallets/wallet-a.recovery \
  --log-level info

./galbend-testnet \
  --data-dir ./testnet_workspace/node-b \
  --wallet --wallet-action create \
  --wallet-file ./testnet_workspace/wallets/wallet-b.wallet \
  --wallet-password-file ./testnet_workspace/wallets/b.pass \
  --wallet-recovery-file ./testnet_workspace/wallets/wallet-b.recovery \
  --log-level info
```

View wallet addr:

```bash
./galbend-testnet \
  --data-dir ./testnet_workspace/node-b \
  --wallet \
  --wallet-action inspect \
  --wallet-file ./testnet_workspace/wallets/wallet-b.wallet \
  --wallet-password-file ./testnet_workspace/wallets/b.pass \
  --log-level info
```

Start two nodes:

```bash
# Terminal 1 - Nodo A + minero CPU (recompensa a PAYOUT_ADDR_A)
./galbend-testnet \
  --data-dir ./testnet_workspace/node-a \
  --p2p-port 28444 \
  --p2p-local-only \
  --wallet --wallet-file ./testnet_workspace/wallets/wallet-a.wallet \
  --wallet-password-file ./testnet_workspace/wallets/a.pass \
  --mining \
  --miner-path ../galben-miner/target/release/galben-miner \
  --mining-address "glb1XFImD_YvUjNRKtPXkymxyCtV30hDIeCYVJDLcbia9cPRhfOiTaHDACVCUDK7Gggf6WEpww" \
  --miner-backend cpu \
  --miner-threads 2 \
  --log-level info

# Terminal 2 - Nodo B enlazado a Nodo A (también puedes añadir --mining con otro --p2p-port)
./galbend-testnet \
  --data-dir ./testnet_workspace/node-b \
  --p2p-port 28445 \
  --p2p-local-only \
  --p2p-bootstrap /ip4/127.0.0.1/tcp/28444/p2p/12D3KooWP93K519rpPcoZcR4J1ZSAeL1AuuNmUaxbpvJ1qua4djE \
  --wallet --wallet-file ./testnet_workspace/wallets/wallet-b.wallet \
  --wallet-password-file ./testnet_workspace/wallets/b.pass \
  --log-level info
```

Check balance:

```bash
../galben-cli/galben-cli \
  --socket ./testnet_workspace/rpc/node-b.sock \
  --token-file ./testnet_workspace/rpc/token.json \
  wallet balance --address "glb1-bjLiPMqXiRwyoNJexffSO6CVe291tW9yH2fML9YZto9tSBhquCCrXTVIG7OZivrGMYmhA"
```